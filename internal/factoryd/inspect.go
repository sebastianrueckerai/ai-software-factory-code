package factoryd

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// InspectKube is the Kubernetes an inspection needs: create its pod, read
// its state, follow its log and delete it. The production client and
// kubetest both satisfy it.
type InspectKube interface {
	CreatePod(ctx context.Context, namespace, name string, pod map[string]any) error
	PodDiagnosis(ctx context.Context, namespace, name string) (kube.PodDiagnosis, error)
	PodLog(ctx context.Context, namespace, name string) (io.ReadCloser, error)
	DeletePod(ctx context.Context, namespace, name string) error
}

// The callers an inspection's log line names: the console's project agent
// and the architect.
const (
	InspectCallerConsole   = "project-agent"
	InspectCallerArchitect = "architect"
)

// ErrInspectBusy refuses a third command of a project while two run.
var ErrInspectBusy = errors.New("two inspect commands of this project run: wait for one to end")

// An inspection's times. inspectLimit is the pod's active deadline, which
// the kubelet enforces: the command runs 60 seconds at most. inspectWait is
// how long Inspect waits for the pod's end, the limit and a margin for the
// kubelet's report; inspectPoll is how often it reads the pod.
var (
	inspectLimit = 60 * time.Second
	inspectWait  = 75 * time.Second
	inspectPoll  = time.Second
)

const (
	inspectMost     = 2       // the commands of one project that run at once
	inspectLogMax   = 1 << 20 // bytes of a pod's log that Inspect reads
	inspectCommand  = 8 << 10 // the most bytes of a command
	inspectDeadline = 5       // seconds between the limit's SIGTERM and the kubelet's SIGKILL
	// inspectKubeconfig is in the gate's image: the gate's kubectl proxy
	// at its short name, no user and no namespace
	inspectKubeconfig = "/etc/gate/kubeconfig"
)

// inspectLive counts the inspections running by project, under inspectMu:
// factoryd runs as one replica.
var (
	inspectMu   sync.Mutex
	inspectLive = map[string]int{}
)

// Inspect runs command for project p in one pod beside p's gate and
// answers the pod's exit line over its log, scrubbed by scrub and cut at
// the check-in's cap. The first line is `exit <code>, <n> bytes`, `none`
// for a code the pod never reported, and names the limit of 60 seconds
// when the deadline stopped the command. The pod is deleted on every end.
// At most two commands of a project run at once: a third gets
// ErrInspectBusy, logged as a refused run. Each call writes one log line.
func Inspect(ctx context.Context, k InspectKube, p kernel.Project, image, pullSecret, caller, command string, scrub func(string) string) (string, error) {
	switch {
	case p.Name == "":
		return "", &HealthRefusal{http.StatusConflict, "no project is named, so there is no gate to inspect through"}
	case strings.TrimSpace(command) == "" || len(command) > inspectCommand:
		return "", &HealthRefusal{http.StatusBadRequest, fmt.Sprintf("the command must hold 1 to %d bytes", inspectCommand)}
	case image == "":
		return "", &HealthRefusal{http.StatusServiceUnavailable, "no image of the gate is configured, so no inspection pod can start"}
	}
	if scrub == nil {
		scrub = redact.New().String
	}
	sum := sha256.Sum256([]byte(command))
	line := func(code string, n int) {
		log.Printf("inspect: project=%s caller=%s exit=%s bytes=%d sha=%s", p.Name, caller, code, n, hex.EncodeToString(sum[:])[:12])
	}
	release, err := inspectAdmit(p.Name)
	if err != nil {
		line("refused", 0)
		return "", err
	}
	defer release()
	code, n, answer, err := inspectRun(ctx, k, p, image, pullSecret, command, scrub)
	line(code, n)
	return answer, err
}

// inspectAdmit takes one of the two places of project's running
// inspections and answers its release, or ErrInspectBusy.
func inspectAdmit(project string) (func(), error) {
	inspectMu.Lock()
	defer inspectMu.Unlock()
	if inspectLive[project] >= inspectMost {
		return nil, ErrInspectBusy
	}
	inspectLive[project]++
	return func() {
		inspectMu.Lock()
		defer inspectMu.Unlock()
		if inspectLive[project]--; inspectLive[project] <= 0 {
			delete(inspectLive, project)
		}
	}, nil
}

// inspectRun creates the pod, waits for its end, reads its log and deletes
// it; it answers the exit code as the first line prints it, the bytes of
// the scrubbed log, the answer and the error that stopped it.
func inspectRun(ctx context.Context, k InspectKube, p kernel.Project, image, pullSecret, command string, scrub func(string) string) (string, int, string, error) {
	ns := kernel.GateNamespace(p.GateName())
	name := "inspect-" + strings.ToLower(rand.Text()[:10])
	if err := k.CreatePod(ctx, ns, name, inspectPod(p, image, pullSecret, command)); err != nil {
		return "none", 0, "", fmt.Errorf("the inspection pod was not created: %w", err)
	}
	defer inspectDelete(ctx, k, ns, name)
	d, stopped, err := inspectEnd(ctx, k, ns, name)
	if err != nil {
		return "none", 0, "", err
	}
	code, note := "none", ""
	if stopped {
		note = inspectDeadlineNote()
	} else {
		code, note = inspectExit(d)
	}
	text := ""
	if code != "none" {
		text, err = inspectLogText(ctx, k, ns, name, scrub)
		if err != nil {
			return code, 0, "", err
		}
	}
	out, cut := worker.CutToolOutput(text)
	head := fmt.Sprintf("exit %s, %d bytes", code, len(text))
	if note != "" {
		head += ", " + note
	}
	if cut {
		out += fmt.Sprintf("\n[output cut at %d of %d bytes: make the command print less]", len(out), len(text))
	}
	return code, len(text), head + "\n" + out, nil
}

// inspectDelete deletes the pod on every end, on a context of its own
// that outlives the caller's: a cancelled call leaves no pod running.
func inspectDelete(ctx context.Context, k InspectKube, ns, name string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := k.DeletePod(ctx, ns, name); err != nil && !errors.Is(err, kernel.ErrNotFound) {
		log.Printf("inspect: delete pod %s/%s: %v", ns, name, err)
	}
}

// inspectEnd waits for the pod to end and answers its diagnosis. stopped
// says the wait ran out with the pod not ended; an error is the context's
// end, or a state the cluster did not answer for.
func inspectEnd(ctx context.Context, k InspectKube, ns, name string) (kube.PodDiagnosis, bool, error) {
	end := time.Now().Add(inspectWait)
	for {
		if err := ctx.Err(); err != nil {
			return kube.PodDiagnosis{}, false, err
		}
		d, err := k.PodDiagnosis(ctx, ns, name)
		if err == nil && (d.Phase == "Succeeded" || d.Phase == "Failed") {
			return d, false, nil
		}
		left := time.Until(end)
		if left <= 0 {
			if err != nil {
				return kube.PodDiagnosis{}, false, fmt.Errorf("the inspection pod's state was not read: %w", err)
			}
			return kube.PodDiagnosis{}, true, nil
		}
		select {
		case <-ctx.Done():
			return kube.PodDiagnosis{}, false, ctx.Err()
		case <-time.After(min(inspectPoll, left)):
		}
	}
}

// inspectExit is the code the ended pod's container reports, none when no
// container ended, and the note its exit line adds: the limit when the
// deadline stopped the command, else a reason the kubelet wrote.
func inspectExit(d kube.PodDiagnosis) (code, note string) {
	code = "none"
	for _, c := range d.Containers {
		if c.State != "terminated" {
			continue
		}
		code = strconv.FormatInt(int64(c.ExitCode), 10)
		if c.Reason != "" && c.Reason != "Completed" && c.Reason != "Error" {
			note = c.Reason
		}
		break
	}
	switch {
	case d.Reason == "DeadlineExceeded" || note == "DeadlineExceeded":
		note = inspectDeadlineNote()
	case d.Reason != "":
		note = d.Reason
	}
	return code, note
}

func inspectDeadlineNote() string {
	return "stopped at the limit of " + strconv.FormatInt(int64(inspectLimit/time.Second), 10) + " seconds"
}

// inspectLogText is the ended pod's log, scrubbed, read to inspectLogMax
// bytes: a command's 50 MB end at the cap and the answer names the cut.
func inspectLogText(ctx context.Context, k InspectKube, ns, name string, scrub func(string) string) (string, error) {
	rc, err := k.PodLog(ctx, ns, name)
	if err != nil {
		return "", fmt.Errorf("the inspection pod ended but its log was not read: %w", err)
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, inspectLogMax))
	if err != nil {
		return "", fmt.Errorf("the inspection pod's log was cut off: %w", err)
	}
	return scrub(string(b)), nil
}

// inspectPod is the pod of one command of project p: the gate's image
// under bash -lc in the gate's namespace, under gVisor as the image's user
// with no token and no volume, bounded by the limit's seconds and the
// grace after it, half a CPU and 256 Mi. It reaches the gate by its short
// name, as the image's kubeconfig and GATE_GIT say, and beside the
// factory's gate the database through pgbouncer. Its label is the
// project's name, which the gate's policy admits it by, and the policy
// inspect of the gate's namespace lets it reach nothing but the gate and
// kube-dns for the gate's name.
func inspectPod(p kernel.Project, image, pullSecret, command string) map[string]any {
	env := []any{
		map[string]any{"name": "KUBECONFIG", "value": inspectKubeconfig},
		map[string]any{"name": "GATE_GIT", "value": "git://gate:" + strconv.Itoa(kernel.GateGitPort) + "/"},
	}
	if p.GateName() == kernel.FactoryGate {
		for _, e := range [][2]string{{"PGHOST", "gate"}, {"PGPORT", strconv.Itoa(kernel.GatePGPort)}, {"PGUSER", "factory_reader"}, {"PGDATABASE", "gateway"}} {
			env = append(env, map[string]any{"name": e[0], "value": e[1]})
		}
	}
	pod := map[string]any{
		"metadata": map[string]any{"labels": map[string]string{kube.InspectLabel: p.Name}},
		"spec": map[string]any{
			"restartPolicy":                 "Never",
			"runtimeClassName":              "gvisor",
			"automountServiceAccountToken":  false,
			"activeDeadlineSeconds":         int64(inspectLimit / time.Second),
			"terminationGracePeriodSeconds": inspectDeadline,
			"securityContext": map[string]any{"runAsNonRoot": true, "runAsUser": 1000, "runAsGroup": 1000,
				"seccompProfile": map[string]any{"type": "RuntimeDefault"}},
			"containers": []any{map[string]any{
				"name": "inspect", "image": image, "command": []any{"bash", "-lc", command},
				"env":             env,
				"securityContext": map[string]any{"allowPrivilegeEscalation": false, "capabilities": map[string]any{"drop": []any{"ALL"}}},
				"resources": map[string]any{
					"requests": map[string]any{"cpu": "500m", "memory": "256Mi"},
					"limits":   map[string]any{"cpu": "500m", "memory": "256Mi"},
				},
			}},
		},
	}
	if pullSecret != "" {
		pod["spec"].(map[string]any)["imagePullSecrets"] = []any{map[string]any{"name": pullSecret}}
	}
	return pod
}
