package factoryd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

const (
	healthMessageMax = 200
	healthTextMax    = 12 << 10
	healthNamesMax   = 20
)

func healthStamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func capRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// HealthText is h as plain Lines, cut on a line boundary at about 12 KiB.
func HealthText(h kube.DeploymentHealth) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Deployment %s in namespace %s: %d of %d ready (%d updated, %d available)\n", h.Name, h.Namespace, h.Ready, h.Desired, h.Updated, h.Available)
	// the ReplicaSets that hold pods by name, the old ones a Deployment keeps
	// at zero by their number
	var rs []string
	older := 0
	for _, r := range h.ReplicaSets {
		if r.Replicas == 0 && r.Ready == 0 {
			older++
			continue
		}
		rev := "no revision"
		if r.Revision != "" {
			rev = "revision " + r.Revision
		}
		rs = append(rs, fmt.Sprintf("%s (%s, %d of %d ready)", r.Name, rev, r.Ready, r.Replicas))
	}
	if older > 0 {
		rs = append(rs, fmt.Sprintf("%d older at 0 replicas", older))
	}
	b.WriteString("ReplicaSets: " + cmp.Or(strings.Join(rs, ", "), "none") + "\n")
	if len(h.Pods) == 0 {
		b.WriteString("Pods: none\n")
	} else {
		b.WriteString("Pods:\n")
	}
	for _, p := range h.Pods {
		ready := "not ready"
		if p.Ready {
			ready = "ready"
		}
		fmt.Fprintf(&b, "- %s (ReplicaSet %s): %s, %s", p.Name, p.ReplicaSet, p.Phase, ready)
		if !p.Started.IsZero() {
			b.WriteString(", started " + healthStamp(p.Started))
		}
		if !p.Deleting.IsZero() {
			b.WriteString(", deleting since " + healthStamp(p.Deleting))
		}
		b.WriteString("\n")
		for _, c := range p.Containers {
			fmt.Fprintf(&b, "  container %s: %s", c.Name, textutil.Plural(c.Restarts, "restart", "restarts"))
			switch c.State {
			case "running":
				b.WriteString(", running since " + healthStamp(c.At))
			case "waiting":
				b.WriteString(", waiting: " + cmp.Or(c.Reason, "no reason given"))
			case "terminated":
				fmt.Fprintf(&b, ", terminated %s: %s, exit code %d", healthStamp(c.At), cmp.Or(c.Reason, "no reason given"), c.ExitCode)
			}
			if c.Last == nil {
				b.WriteString(", no earlier termination")
			} else {
				fmt.Fprintf(&b, ", last terminated %s: %s, exit code %d", healthStamp(c.Last.At), cmp.Or(c.Last.Reason, "no reason given"), c.Last.ExitCode)
			}
			b.WriteString("\n")
		}
	}
	if len(h.Events) == 0 {
		b.WriteString("Events of the last hour: none\n")
	} else {
		b.WriteString("Events of the last hour, oldest first (Kubernetes' own counts):\n")
	}
	for _, e := range h.Events {
		fmt.Fprintf(&b, "- %s %s %s %s x%d: %s\n", healthStamp(e.Time), e.Kind, e.Name, e.Reason, e.Count, capRunes(textutil.OneLine(e.Message), healthMessageMax))
	}
	out := strings.TrimRight(b.String(), "\n")
	if len(out) <= healthTextMax {
		return out
	}
	cut := strings.LastIndex(out[:healthTextMax], "\n")
	return fmt.Sprintf("%s\n[%d bytes cut]", out[:cut], len(out)-cut)
}

// HealthRefusal is a read's refusal as one sentence naming the state and
// the fitting action, with the HTTP status a handler answers it with.
type HealthRefusal struct {
	Status int
	Msg    string
}

func (e *HealthRefusal) Error() string { return e.Msg }

// DeploymentHealthReader is the Kubernetes reads DeploymentHealthText needs.
type DeploymentHealthReader interface {
	DeploymentHealth(ctx context.Context, namespace, name string, now time.Time) (kube.DeploymentHealth, error)
	Deployments(ctx context.Context, namespace string) ([]kube.DeploymentState, error)
}

var dnsSubdomain = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)

// DnsLabel matches a DNS label: lowercase letters and digits with inner dashes.
var DnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// DeploymentHealthText reads deployment of project p: in namespace, which
// must be one of the project's, or, with none given, in the first of the
// project's namespaces that holds it. A *HealthRefusal says what to change.
func DeploymentHealthText(ctx context.Context, r DeploymentHealthReader, p kernel.Project, deployment, namespace string, now time.Time) (string, error) {
	refuse := func(status int, f string, args ...any) error {
		return &HealthRefusal{Status: status, Msg: fmt.Sprintf(f, args...)}
	}
	if len(deployment) == 0 || len(deployment) > 253 || !dnsSubdomain.MatchString(deployment) {
		return "", refuse(http.StatusBadRequest, "deployment must be a Deployment's name (lower-case letters, digits, '-' and '.', at most 253 characters), as the cluster lists it")
	}
	if namespace != "" && !DnsLabel.MatchString(namespace) {
		return "", refuse(http.StatusBadRequest, "namespace must be a namespace's name (lower-case letters, digits and '-', at most 63 characters), or be left out")
	}
	if len(p.Namespaces) == 0 {
		return "", refuse(http.StatusForbidden, "project %s has no namespaces: add one to the project's file before reading a Deployment", p.Name)
	}
	search := p.Namespaces
	if namespace != "" {
		if !slices.Contains(p.Namespaces, namespace) {
			return "", refuse(http.StatusForbidden, "namespace %s is none of project %s's namespaces (%s): name one or leave namespace out", namespace, p.Name, strings.Join(p.Namespaces, ", "))
		}
		search = []string{namespace}
	}
	// a namespace that refuses or fails does not stop the search: it is the
	// answer only when no other holds the Deployment
	var failed error
	for _, ns := range search {
		h, err := r.DeploymentHealth(ctx, ns, deployment, now)
		switch {
		case err == nil:
			return HealthText(h), nil
		case errors.Is(err, kernel.ErrNotFound):
		case failed != nil:
		case errors.Is(err, kube.ErrForbidden):
			failed = refuse(http.StatusForbidden, "factoryd may not read pods and events in namespace %s: bind ClusterRole factoryd-health to ServiceAccount factory/factoryd there", ns)
		default:
			log.Printf("deployment health %s/%s: %v", ns, deployment, err)
			failed = refuse(http.StatusBadGateway, "the cluster did not answer the read of Deployment %s in namespace %s: try again shortly", deployment, ns)
		}
	}
	if failed != nil {
		return "", failed
	}
	return "", refuse(http.StatusNotFound, "no Deployment %s in namespace %s of project %s; %s; factoryd reads only the project's namespaces",
		deployment, strings.Join(search, " or "), p.Name, deploymentNames(ctx, r, search))
}

// deploymentNames names the Deployments of namespaces for a refusal, sorted
// and at most healthNamesMax of them.
func deploymentNames(ctx context.Context, r DeploymentHealthReader, namespaces []string) string {
	var names []string
	for _, ns := range namespaces {
		ds, err := r.Deployments(ctx, ns)
		if err != nil {
			log.Printf("deployment health: list the Deployments of %s: %v", ns, err)
			return "check the name"
		}
		for _, d := range ds {
			names = append(names, d.Name)
		}
	}
	slices.Sort(names)
	names = slices.Compact(names)
	switch {
	case len(names) == 0:
		return "it has no Deployment"
	case len(names) > healthNamesMax:
		return fmt.Sprintf("its Deployments: %s and %d more", strings.Join(names[:healthNamesMax], ", "), len(names)-healthNamesMax)
	}
	return "its Deployments: " + strings.Join(names, ", ")
}

// HealthStore is what the health hand-over reads: the task and its project.
type HealthStore interface {
	Task(ctx context.Context, id string) (kernel.Task, bool, error)
	ProjectByRepository(ctx context.Context, repository string) (kernel.Project, bool, error)
}

// DeploymentHealthHandler is POST /internal/deployment-health, the
// gateway's hand-over of an agent's read of a Deployment of its project
// (behind the gateway's bearer).
func DeploymentHealthHandler(store HealthStore, kube DeploymentHealthReader, now func() time.Time) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			TaskID     string `json:"task_id"`
			Deployment string `json:"deployment"`
			Namespace  string `json:"namespace"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
			http.Error(w, "body: "+err.Error(), http.StatusBadRequest)
			return
		}
		if in.TaskID == "" {
			http.Error(w, "task_id is required", http.StatusBadRequest)
			return
		}
		ctx := r.Context()
		t, ok, err := store.Task(ctx, in.TaskID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if !ok {
			http.Error(w, "no task "+in.TaskID, http.StatusNotFound)
			return
		}
		if kernel.Final(t.Status) {
			http.Error(w, "task "+in.TaskID+" is "+t.Status, http.StatusConflict)
			return
		}
		p, ok, err := store.ProjectByRepository(ctx, t.Repository)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if !ok {
			http.Error(w, "no project owns the repository "+t.Repository+" of task "+in.TaskID, http.StatusConflict)
			return
		}
		if !p.Active() {
			http.Error(w, "project "+p.Name+" of task "+in.TaskID+" is not active: its Deployments are not read", http.StatusConflict)
			return
		}
		text, err := DeploymentHealthText(ctx, kube, p, in.Deployment, in.Namespace, now())
		var no *HealthRefusal
		switch {
		case errors.As(err, &no):
			http.Error(w, no.Msg, no.Status)
		case err != nil:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		default:
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]string{"text": text}) // #nosec G104 -- best-effort response write
		}
	}
}

// routes are the gateway's deployment_health and ci_log reads and a project's
// read of its release, which carries its own read token.
func (r *roll) routes(store *PGStore, kube *kube.InClusterKube) []Route {
	return []Route{
		{"POST /internal/deployment-health", BearerGateway, DeploymentHealthHandler(store, kube, time.Now)},
		{"POST /internal/ci-log", BearerGateway, CILogHandler(store, r.forgejo, func(s string) string { return r.Scrub.String(s) })},
		{"GET /projects/{name}/release", BearerNone, ProjectReleaseHandler(store, kube, store, time.Now)},
	}
}
