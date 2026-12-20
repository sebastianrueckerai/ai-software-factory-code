package factoryd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"reflect"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// AdmitLeases brings every agent namespace's egress policy in line with
// its task's live leases and the registries its image reaches, as the
// task row records them: it reads the live policy and applies the desired
// one when they differ, so a new lease's address joins, an ended one
// leaves, and an edit or loss out of band is repaired on the next pass.
func (r *session) AdmitLeases(ctx context.Context) error {
	leased, err := r.cfg.Leases.LiveAddresses(ctx)
	if err != nil {
		return fmt.Errorf("read leases: %w", err)
	}
	infos, err := r.kube.ListNamespacesByLabel(ctx, "factory.ai/task", "")
	if err != nil {
		return fmt.Errorf("list agent namespaces: %w", err)
	}
	var errs []error
	for _, info := range infos {
		ns := info.Name
		id := strings.TrimPrefix(ns, r.cfg.AgentNamespacePrefix)
		if info.Terminating {
			// its contents are being garbage-collected away: a policy
			// write there fails and the namespace needs none any more.
			// A wait that holds a live lease back is observable in
			// factoryd's log and on the task's timeline (roadmap 188);
			// an ordinary teardown holds nothing back and says nothing.
			if len(leased[id]) > 0 {
				r.observeNamespaceWait(ctx, ns, leased[id])
			}
			continue
		}
		if id == ns || strings.HasPrefix(id, "ci-") || strings.HasPrefix(id, "upstream-") {
			continue
		}
		t, _, err := r.store.Task(ctx, id)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", ns, err))
			continue
		}
		egress := worker.SandboxRegistries
		if t.ImageDigest != "" {
			egress = t.ImageEgress
		}
		gate, _ := r.taskGate(t.Repository)
		want := r.workerEgressSpec(egress, leased[id], gate)
		have, err := r.kube.CiliumNetworkPolicySpec(ctx, ns, sessionfacts.WorkerEgress)
		if errors.Is(err, kube.ErrForbidden) {
			// no RoleBinding yet or any more: setupNamespace applies the
			// policy itself, and a torn-down namespace needs none
			continue
		}
		if err != nil && !errors.Is(err, kernel.ErrNotFound) {
			errs = append(errs, fmt.Errorf("%s: %w", ns, err))
			continue
		}
		same, err := sameJSON(have, want)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", ns, err))
			continue
		}
		if same {
			continue
		}
		err = r.kube.ApplyCiliumNetworkPolicy(ctx, ns, sessionfacts.WorkerEgress, want)
		switch {
		case errors.Is(err, kernel.ErrNotFound): // the namespace went meanwhile
		case err != nil:
			errs = append(errs, fmt.Errorf("%s: %w", ns, err))
		default:
			log.Printf("task %s: egress admits leased servers %v", id, leased[id])
		}
	}
	return errors.Join(errs...)
}

// observeNamespaceWait makes the lease admission's wait out of a terminating
// namespace observable: factoryd's log names the namespace and the live
// leases it holds back, and the task's timeline carries one namespace_wait
// step per round that still found it terminating.
func (r *session) observeNamespaceWait(ctx context.Context, ns string, leases []string) {
	id := strings.TrimPrefix(ns, r.cfg.AgentNamespacePrefix)
	if id == ns || id == "" {
		return // not an agent namespace: no task to record on
	}
	log.Printf("task %s: namespace %s is terminating: waited out; its egress policy admits none of the leased servers %v until it is gone or active again", id, ns, leases)
	r.record(ctx, id, "namespace_wait", map[string]any{"namespace": ns, "waited": "terminating", "leases": leases})
}

// BindTaskNamespace puts factoryd's RoleBinding into a task namespace, as
// setupNamespace does before it writes anything there: an acceptance test
// scripts the namespaces the production client reads and writes.
func (r *session) BindTaskNamespace(ctx context.Context, ns string) error {
	return r.kube.Create(ctx, "/apis/rbac.authorization.k8s.io/v1/namespaces/"+ns+"/rolebindings", map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding",
		"metadata": map[string]any{"name": "factoryd"},
		"roleRef":  map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": "factoryd-task"},
		"subjects": []any{map[string]any{"kind": "ServiceAccount", "name": "factoryd", "namespace": r.cfg.FactoryNamespace}},
	})
}

// sameJSON compares two objects as their JSON: the live policy's spec
// decoded from the API against the desired one built in Go.
func sameJSON(a, b any) (bool, error) {
	ja, err := json.Marshal(a)
	if err != nil {
		return false, err
	}
	jb, err := json.Marshal(b)
	if err != nil {
		return false, err
	}
	var na, nb any
	if err := json.Unmarshal(ja, &na); err != nil {
		return false, err
	}
	if err := json.Unmarshal(jb, &nb); err != nil {
		return false, err
	}
	return reflect.DeepEqual(na, nb), nil
}

// RecordCommissioned puts each agent server gone live on its task's
// timeline: the commissioning gate, from the request to the server's live
// moment.
func (r *session) RecordCommissioned(ctx context.Context) error {
	cs, err := r.cfg.Leases.ClaimCommissioned(ctx)
	if err != nil {
		return err
	}
	for _, c := range cs {
		r.record(ctx, c.TaskID, "commissioned", map[string]any{"resource": c.ID, "server_type": c.ServerType,
			"started": textutil.RFC3339(c.Requested), "live": textutil.RFC3339(c.Live)})
	}
	return nil
}

// LeaseLoop runs AdmitLeases and RecordCommissioned every interval until
// ctx ends.
func (r *session) LeaseLoop(ctx context.Context, every time.Duration) {
	for {
		if err := r.AdmitLeases(ctx); err != nil {
			log.Printf("lease admission: %v", err)
		}
		if err := r.RecordCommissioned(ctx); err != nil {
			log.Printf("commissioning on the timeline: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// takeRaise reads the card's row: a raise of its agent time past what the
// session took moves deadline, the supervisor's and the watch's span out by
// as much as the window allows, the live row keeps them and the budget
// while the session holds it, and the watch owes the agent the line on it;
// the money reaches the session at its next call. It answers the row, ok
// false when it could not be read.
func (r *session) takeRaise(ctx context.Context, t kernel.Task, s sessionSpec, w *limitWatch, sup *Supervisor, deadline *time.Time) (kernel.Task, bool) {
	cur, ok, err := r.store.Task(ctx, t.ID)
	if err != nil {
		log.Printf("task %s: read the card's spend: %v", t.ID, err)
		return kernel.Task{}, false
	}
	if !ok {
		return kernel.Task{}, false
	}
	grew, cents := cur.Usage.TimeAdded()-w.added, kernel.Cents(cur.BudgetEUR)-kernel.Cents(w.budget)
	if grew <= 0 && cents <= 0 {
		return cur, true
	}
	w.added, w.budget = cur.Usage.TimeAdded(), cur.BudgetEUR
	d := s.lengthened(*deadline, grew).Sub(*deadline)
	if d > 0 {
		*deadline = deadline.Add(d)
		sup.Lengthen(d)
	}
	if err := r.store.SetLiveSessionDeadline(ctx, t.ID, s.owner, *deadline, w.added, w.budget); err != nil {
		log.Printf("task %s: session %s: record the deadline a raise moved: %s", t.ID, s.id, r.scrub(err.Error()))
	}
	w.Lengthen(max(grew, 0), d, max(cents, 0), cur.EnforcedSpent(), cur.BudgetEUR, time.Now())
	return cur, true
}
