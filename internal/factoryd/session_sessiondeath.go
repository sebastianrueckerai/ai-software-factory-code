package factoryd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// DeathReader reads how a pod ended: the pod, its node, its kills in the
// incident log and the nodes' kernel logs, and the watched services'
// restarts in its life. A nil cluster or kernel skips its reads.
type DeathReader struct {
	Kube    kube.Kube
	Cluster kube.ClusterStore
	Kernel  kube.KernelSource
	Wait    time.Duration
	// Poll is how often the wait asks again; zero is killPoll
	Poll time.Duration
	// Margin is the time the reads leave before their context's deadline:
	// deathMargin for the rest of a session's or a gate's end
	Margin time.Duration
	// Scrub scrubs what the reads log
	Scrub *redact.Scrubber
}

const (
	// deathWait bounds the wait for a kill line of a pod that a kill
	// ended: a memory guard's kill reaches SigNoz seconds after it.
	deathWait = 90 * time.Second
	killPoll  = 15 * time.Second
	// deathMargin is the time a read leaves before its context's deadline
	// for the rest of the end it is part of.
	deathMargin = 30 * time.Second
	// restartKill is how close to a restart a kill of its pod names its
	// cause.
	restartKill = time.Minute
	// notReadyWindow is how long before its end a node going NotReady
	// counts as what ended the session.
	notReadyWindow = 15 * time.Minute
)

// deathOf reads the death of a session's pod.
func (r *session) deathOf(ctx context.Context, in sessionfacts.DeathInput) kube.DeathRecord {
	return DeathReader{Kube: r.kube, Cluster: r.cfg.Cluster, Kernel: r.cfg.Kernel, Wait: deathWait, Margin: deathMargin, Scrub: r.Scrub}.Read(ctx, in)
}

// putDeath stores a session's death record; a failed write is logged, the
// session's end goes on.
func (r *session) putDeath(ctx context.Context, taskID, sessionID string, rec kube.DeathRecord) {
	if r.cfg.Cluster == nil {
		return
	}
	if err := r.cfg.Cluster.PutPodDeath(ctx, kube.PodDeath{Kind: "session", TaskID: taskID, SessionID: sessionID, Record: rec}); err != nil {
		log.Printf("task %s: store the death of session %s: %s", taskID, sessionID, r.Scrub.String(err.Error()))
	}
}

// logf logs a line of the reads through the scrubber: a store's or a
// source's error can quote a secret.
func (d DeathReader) logf(format string, a ...any) {
	log.Print(d.Scrub.String(fmt.Sprintf(format, a...)))
}

func (d DeathReader) Read(ctx context.Context, in sessionfacts.DeathInput) kube.DeathRecord {
	// the wait for a kill line ends at waitEnd, and no kernel read outlasts
	// it; the first read may take one poll when the wait is shorter. Both
	// leave the margin before the context's deadline.
	start, poll := time.Now(), cmp.Or(d.Poll, killPoll)
	waitEnd, firstEnd := start.Add(d.Wait), start.Add(max(d.Wait, poll))
	if dl, ok := ctx.Deadline(); ok {
		waitEnd, firstEnd = activityio.Earliest(waitEnd, dl.Add(-d.Margin)), activityio.Earliest(firstEnd, dl.Add(-d.Margin))
	}
	f := kube.DeathFacts{StoppedByFactory: in.StoppedByFactory, AfterRestart: in.AfterRestart, Reported: in.Reported, Decided: in.Decided, BootAtStart: in.Boot,
		Started: in.Started, Ended: in.Ended, LastCommand: in.LastCommand}
	pod, err := d.Kube.PodDiagnosis(ctx, in.Ns, in.Pod)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		f.PodGone = true
	case err != nil:
		d.logf("death of pod %s/%s: read the pod: %v", in.Ns, in.Pod, err)
	}
	f.Pod = pod
	if f.Events, err = d.Kube.PodEvents(ctx, in.Ns, in.Pod); err != nil {
		d.logf("death of pod %s/%s: read its events: %v", in.Ns, in.Pod, err)
	}
	if in.Uid != "" {
		f.Pod.UID = in.Uid
	}
	if in.Node != "" {
		f.Pod.Node = in.Node
	}
	// no rule reads the node of an end the worker reported
	if f.Pod.Node != "" && !in.Reported {
		n, err := d.Kube.NodeState(ctx, f.Pod.Node)
		switch {
		case err == nil:
			f.Node = &n
		case errors.Is(err, kernel.ErrNotFound):
			f.NodeGone = true
		default:
			d.logf("death of pod %s/%s: read node %s: %v", in.Ns, in.Pod, f.Pod.Node, err)
		}
	}
	var life []kube.PlatformIncident
	if d.Cluster != nil {
		if life, err = d.Cluster.PlatformIncidents(ctx, in.Started, in.Ended, 0); err != nil {
			d.logf("death of pod %s/%s: read the incidents of its life: %v", in.Ns, in.Pod, err)
		}
	}
	// a flip of the node counts in the session's last minutes only: an
	// early one the session outlived does not outrank its own later end
	flips := in.Ended.Add(-notReadyWindow)
	if flips.Before(in.Started) {
		flips = in.Started
	}
	f.NodeNotReadyDuring = !(in.Live || in.StoppedByFactory) && f.Pod.Node != "" && slices.ContainsFunc(life, func(p kube.PlatformIncident) bool {
		return p.Kind == kube.IncidentNodeNotReady && (p.Subject == f.Pod.Node || p.Node == f.Pod.Node) && !p.At.Before(flips) && !p.At.After(in.Ended)
	})
	seen := map[string]bool{}
	add := func(key string, k kube.KernelKill) {
		if !seen[key] {
			seen[key] = true
			f.Kills = append(f.Kills, k)
		}
	}
	// readStored takes the pod's kills the incident pass recorded
	readStored := func() {
		if d.Cluster == nil || f.Pod.UID == "" {
			return
		}
		incidents, err := d.Cluster.PodIncidents(ctx, f.Pod.UID)
		if err != nil {
			d.logf("death of pod %s/%s: read its incidents: %v", in.Ns, in.Pod, err)
		}
		for _, p := range incidents {
			if k, ok := killOfIncident(p); ok {
				add(p.Key, k)
			}
		}
	}
	// readKernel asks the nodes' kernel logs for the pod's kills, at most
	// until end; false when there is nothing to ask or the source failed
	readKernel := func(end time.Time) bool {
		if d.Kernel == nil || f.Pod.UID == "" {
			return false
		}
		kctx, cancel := context.WithDeadline(ctx, end)
		defer cancel()
		lines, err := d.Kernel.KernelLines(kctx, in.Started.Add(-time.Minute), time.Now(), f.Pod.UID)
		if err != nil {
			d.logf("death of pod %s/%s: read the kernel lines: %v", in.Ns, in.Pod, err)
			return false
		}
		for _, k := range lines {
			if k.PodUID == f.Pod.UID {
				add(kube.KmsgKey(k), k)
			}
		}
		return true
	}
	// no kill line names an end the worker reported
	asked := false
	if !in.Reported {
		readStored()
		asked = readKernel(firstEnd)
	}
	r := kube.Classify(f)
	// a kill ends a container 137, or 128 when gVisor loses its sandbox;
	// containerd's StartError is 128 too, and nothing killed it. After
	// factoryd's own stop a kill is the kubelet's at the grace's end
	killed := slices.ContainsFunc(f.Pod.Containers, func(c kube.ContainerState) bool {
		return c.State == "terminated" && (c.ExitCode == 137 || c.ExitCode == 128 && c.Reason != "StartError")
	})
	if asked && !in.StoppedByFactory && r.Rule == kube.RuleNone && killed {
	wait:
		for time.Now().Before(waitEnd) {
			select {
			case <-ctx.Done():
				break wait
			case <-time.After(min(poll, time.Until(waitEnd))):
			}
			readStored()
			// the wait's end has come: no kernel read has time left
			if !time.Now().Before(waitEnd) {
				r = kube.Classify(f)
				break
			}
			ok := readKernel(waitEnd)
			if r = kube.Classify(f); !ok || r.Rule != kube.RuleNone {
				break
			}
		}
	}
	for _, e := range f.Events {
		e.Message = ""
		r.Events = append(r.Events, e)
	}
	r.Started, r.KernelRead = in.Started, asked
	r.Restarts = d.restarts(ctx, in, life)
	return r
}

// restarts are the watched services' restarts among the incidents of the
// pod's life, each with the kill of its own pod within a minute of it as
// its cause.
func (d DeathReader) restarts(ctx context.Context, in sessionfacts.DeathInput, life []kube.PlatformIncident) []kube.ServiceRestart {
	var out []kube.ServiceRestart
	for _, p := range life {
		if p.Kind != kube.IncidentRestart {
			continue
		}
		s := kube.ServiceRestart{Service: p.Subject, From: p.At}
		if p.Until != nil {
			s.Until = *p.Until
		}
		if p.PodUID != "" {
			own, err := d.Cluster.PodIncidents(ctx, p.PodUID)
			if err != nil {
				d.logf("death of pod %s/%s: read the incidents of %s's pod: %v", in.Ns, in.Pod, p.Subject, err)
			}
			for _, q := range own {
				if k, ok := killOfIncident(q); ok && k.At.Sub(p.At).Abs() <= restartKill {
					s.Cause = k.Source
					break
				}
			}
		}
		out = append(out, s)
	}
	return out
}

// killOfIncident is the kill an incident of the log records.
func killOfIncident(p kube.PlatformIncident) (kube.KernelKill, bool) {
	k := kube.KernelKill{Node: p.Node, PodUID: p.PodUID, At: p.At}
	switch p.Kind {
	case kube.IncidentGuardKill:
		k.Source = "guard"
	case kube.IncidentKernelOOM:
		k.Source = "kernel"
		k.Constraint, _ = p.Detail["constraint"].(string)
	default:
		return kube.KernelKill{}, false
	}
	return k, true
}
