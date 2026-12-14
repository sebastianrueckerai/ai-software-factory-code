package kube

import (
	"context"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	healthEventWindow = time.Hour
	healthEventMax    = 40
	healthEventPage   = 500
	healthEventPages  = 20
)

// DeploymentHealth is what factoryd reads of one Deployment: its
// ReplicaSets, pods with their containers' restarts and last terminations,
// and the last hour's events of those objects.
type DeploymentHealth struct {
	Namespace, Name           string
	Desired                   int
	Ready, Updated, Available int
	ReplicaSets               []HealthReplicaSet
	Pods                      []HealthPod
	Events                    []HealthEvent
}

type HealthReplicaSet struct {
	Name, Revision  string
	Replicas, Ready int
}

type HealthPod struct {
	Name, ReplicaSet, Phase string
	Ready                   bool
	Started, Deleting       time.Time
	Containers              []HealthContainer
}

// HealthContainer is a container's state: State is running, waiting or
// terminated, Reason the waiting or terminated reason, At when it started
// running or finished. Last is the earlier termination, nil without one.
type HealthContainer struct {
	Name     string
	Ready    bool
	Restarts int
	State    string
	Reason   string
	ExitCode int
	At       time.Time
	Last     *HealthTermination
}

type HealthTermination struct {
	Reason   string
	ExitCode int
	At       time.Time
}

type HealthEvent struct {
	Time       time.Time
	Kind, Name string
	Reason     string
	Count      int
	Message    string
}

type kubeContainerState struct {
	Running *struct {
		StartedAt time.Time `json:"startedAt"`
	} `json:"running"`
	Waiting *struct {
		Reason string `json:"reason"`
	} `json:"waiting"`
	Terminated *struct {
		Reason     string    `json:"reason"`
		ExitCode   int       `json:"exitCode"`
		FinishedAt time.Time `json:"finishedAt"`
	} `json:"terminated"`
}

type kubeOwner struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
	UID  string `json:"uid"`
}

// DeploymentHealth reads Deployment name of namespace with its ReplicaSets,
// pods and the last hour's events before now. ErrNotFound: no such
// Deployment; ErrForbidden: factoryd may not read one of the kinds.
func (k *InClusterKube) DeploymentHealth(ctx context.Context, namespace, name string, now time.Time) (DeploymentHealth, error) {
	var d struct {
		Metadata struct {
			UID string `json:"uid"`
		} `json:"metadata"`
		Spec struct {
			Replicas *int `json:"replicas"`
			Selector struct {
				MatchLabels map[string]string `json:"matchLabels"`
			} `json:"selector"`
		} `json:"spec"`
		Status struct {
			ReadyReplicas     int `json:"readyReplicas"`
			UpdatedReplicas   int `json:"updatedReplicas"`
			AvailableReplicas int `json:"availableReplicas"`
		} `json:"status"`
	}
	if err := k.getJSON(ctx, "/apis/apps/v1/namespaces/"+namespace+"/deployments/"+name, &d); err != nil {
		return DeploymentHealth{}, err
	}
	h := DeploymentHealth{Namespace: namespace, Name: name, Desired: 1,
		Ready: d.Status.ReadyReplicas, Updated: d.Status.UpdatedReplicas, Available: d.Status.AvailableReplicas}
	if d.Spec.Replicas != nil {
		h.Desired = *d.Spec.Replicas
	}
	// the labels narrow the lists; the owners decide, so a Deployment that
	// selects by expressions reads too
	var sel []string
	for k, v := range d.Spec.Selector.MatchLabels {
		sel = append(sel, k+"="+v)
	}
	slices.Sort(sel)
	query := ""
	if len(sel) > 0 {
		query = "?" + url.Values{"labelSelector": {strings.Join(sel, ",")}}.Encode()
	}
	base := "/apis/apps/v1/namespaces/" + namespace

	var rss struct {
		Items []struct {
			Metadata struct {
				Name        string            `json:"name"`
				Annotations map[string]string `json:"annotations"`
				Owners      []struct {
					Kind string `json:"kind"`
					UID  string `json:"uid"`
				} `json:"ownerReferences"`
			} `json:"metadata"`
			Spec struct {
				Replicas *int `json:"replicas"`
			} `json:"spec"`
			Status struct {
				ReadyReplicas int `json:"readyReplicas"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := k.getJSON(ctx, base+"/replicasets"+query, &rss); err != nil {
		return h, err
	}
	owned := map[string]bool{}
	for _, rs := range rss.Items {
		if !slices.ContainsFunc(rs.Metadata.Owners, func(o struct {
			Kind string `json:"kind"`
			UID  string `json:"uid"`
		}) bool {
			return o.Kind == "Deployment" && o.UID == d.Metadata.UID
		}) {
			continue
		}
		r := HealthReplicaSet{Name: rs.Metadata.Name, Revision: rs.Metadata.Annotations["deployment.kubernetes.io/revision"], Replicas: 1, Ready: rs.Status.ReadyReplicas}
		if rs.Spec.Replicas != nil {
			r.Replicas = *rs.Spec.Replicas
		}
		owned[r.Name] = true
		h.ReplicaSets = append(h.ReplicaSets, r)
	}
	sort.Slice(h.ReplicaSets, func(i, j int) bool {
		a, _ := strconv.Atoi(h.ReplicaSets[i].Revision)
		b, _ := strconv.Atoi(h.ReplicaSets[j].Revision)
		if a != b {
			return a > b
		}
		return h.ReplicaSets[i].Name < h.ReplicaSets[j].Name
	})

	var pods struct {
		Items []struct {
			Metadata struct {
				Name              string      `json:"name"`
				DeletionTimestamp time.Time   `json:"deletionTimestamp"`
				Owners            []kubeOwner `json:"ownerReferences"`
			} `json:"metadata"`
			Status struct {
				Phase      string    `json:"phase"`
				StartTime  time.Time `json:"startTime"`
				Conditions []struct {
					Type   string `json:"type"`
					Status string `json:"status"`
				} `json:"conditions"`
				ContainerStatuses []struct {
					Name         string             `json:"name"`
					Ready        bool               `json:"ready"`
					RestartCount int                `json:"restartCount"`
					State        kubeContainerState `json:"state"`
					LastState    kubeContainerState `json:"lastState"`
				} `json:"containerStatuses"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := k.getJSON(ctx, "/api/v1/namespaces/"+namespace+"/pods"+query, &pods); err != nil {
		return h, err
	}
	for _, p := range pods.Items {
		i := slices.IndexFunc(p.Metadata.Owners, func(o kubeOwner) bool { return o.Kind == "ReplicaSet" && owned[o.Name] })
		if i < 0 {
			continue
		}
		hp := HealthPod{Name: p.Metadata.Name, ReplicaSet: p.Metadata.Owners[i].Name, Phase: p.Status.Phase,
			Started: p.Status.StartTime, Deleting: p.Metadata.DeletionTimestamp}
		for _, c := range p.Status.Conditions {
			if c.Type == "Ready" {
				hp.Ready = c.Status == "True"
			}
		}
		for _, cs := range p.Status.ContainerStatuses {
			c := HealthContainer{Name: cs.Name, Ready: cs.Ready, Restarts: cs.RestartCount}
			switch s := cs.State; {
			case s.Running != nil:
				c.State, c.At = "running", s.Running.StartedAt
			case s.Waiting != nil:
				c.State, c.Reason = "waiting", s.Waiting.Reason
			case s.Terminated != nil:
				c.State, c.Reason, c.ExitCode, c.At = "terminated", s.Terminated.Reason, s.Terminated.ExitCode, s.Terminated.FinishedAt
			}
			if t := cs.LastState.Terminated; t != nil {
				c.Last = &HealthTermination{Reason: t.Reason, ExitCode: t.ExitCode, At: t.FinishedAt}
			}
			hp.Containers = append(hp.Containers, c)
		}
		h.Pods = append(h.Pods, hp)
	}
	sort.Slice(h.Pods, func(i, j int) bool { return h.Pods[i].Name < h.Pods[j].Name })

	type event struct {
		InvolvedObject struct {
			Kind string `json:"kind"`
			Name string `json:"name"`
		} `json:"involvedObject"`
		Reason         string    `json:"reason"`
		Message        string    `json:"message"`
		Count          int       `json:"count"`
		LastTimestamp  time.Time `json:"lastTimestamp"`
		EventTime      time.Time `json:"eventTime"`
		FirstTimestamp time.Time `json:"firstTimestamp"`
		Series         *struct {
			Count            int       `json:"count"`
			LastObservedTime time.Time `json:"lastObservedTime"`
		} `json:"series"`
	}
	// a busy namespace's events come in pages, each well under call's cap
	var events []event
	for page, next := 0, ""; page < healthEventPages; page++ {
		q := url.Values{"limit": {strconv.Itoa(healthEventPage)}}
		if next != "" {
			q.Set("continue", next)
		}
		var evs struct {
			Metadata struct {
				Continue string `json:"continue"`
			} `json:"metadata"`
			Items []event `json:"items"`
		}
		if err := k.getJSON(ctx, "/api/v1/namespaces/"+namespace+"/events?"+q.Encode(), &evs); err != nil {
			return h, err
		}
		events = append(events, evs.Items...)
		if next = evs.Metadata.Continue; next == "" {
			break
		}
	}
	// a pod's name is its ReplicaSet's and five random characters, and a
	// Deployment keeps its old ReplicaSets: the events of pods already gone
	// stay the Deployment's, another workload's never are
	ownedPod := func(pod string) bool {
		i := strings.LastIndexByte(pod, '-')
		return i > 0 && len(pod)-i-1 == 5 && owned[pod[:i]]
	}
	for _, e := range events {
		o := e.InvolvedObject
		switch {
		case o.Kind == "Deployment" && o.Name == name:
		case o.Kind == "ReplicaSet" && owned[o.Name]:
		case o.Kind == "Pod" && ownedPod(o.Name):
		default:
			continue
		}
		at, count := e.LastTimestamp, e.Count
		if e.Series != nil && !e.Series.LastObservedTime.IsZero() {
			at, count = e.Series.LastObservedTime, max(count, e.Series.Count)
		}
		if at.IsZero() {
			at = e.EventTime
		}
		if at.IsZero() {
			at = e.FirstTimestamp
		}
		if at.IsZero() || at.Before(now.Add(-healthEventWindow)) {
			continue
		}
		h.Events = append(h.Events, HealthEvent{Time: at, Kind: o.Kind, Name: o.Name, Reason: e.Reason, Count: max(count, 1), Message: e.Message})
	}
	sort.SliceStable(h.Events, func(i, j int) bool { return h.Events[i].Time.Before(h.Events[j].Time) })
	if len(h.Events) > healthEventMax {
		h.Events = h.Events[len(h.Events)-healthEventMax:]
	}
	return h, nil
}
