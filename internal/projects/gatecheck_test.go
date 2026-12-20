package projects_test

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

const subjectAccessReviews = "/apis/authorization.k8s.io/v1/subjectaccessreviews"

// gateUser is the account of project's gate.
func gateUser(project string) string {
	return "system:serviceaccount:" + kernel.GateNamespace(project) + ":gate"
}

// reviews are the SubjectAccessReviews the cluster received, each as
// "<user> <verb> <resource>[.<group>] in <namespace>".
func reviews(t *testing.T, r *registerRig) []string {
	t.Helper()
	var out []string
	for _, q := range r.kube.Requests() {
		if q.Method != http.MethodPost || q.Path != subjectAccessReviews {
			continue
		}
		var sar struct {
			Spec struct {
				User  string                                            `json:"user"`
				Attrs struct{ Namespace, Verb, Resource, Group string } `json:"resourceAttributes"`
			} `json:"spec"`
		}
		if err := json.Unmarshal(q.Body, &sar); err != nil {
			t.Fatal(err)
		}
		resource := sar.Spec.Attrs.Resource
		if sar.Spec.Attrs.Group != "" {
			resource += "." + sar.Spec.Attrs.Group
		}
		out = append(out, sar.Spec.User+" "+sar.Spec.Attrs.Verb+" "+resource+" in "+sar.Spec.Attrs.Namespace)
	}
	return out
}

// readGateCards are the cards of source read-gate the store holds, those
// waiting for their face and those waiting for a human.
func readGateCards(t *testing.T, r *registerRig) []kernel.Task {
	t.Helper()
	var out []kernel.Task
	for _, status := range []string{"waiting-agent", "waiting-human"} {
		cards, err := r.store.ListTasksByStatus(context.Background(), status)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cards {
			if c.Source == kernel.SourceReadGate {
				out = append(out, c)
			}
		}
	}
	return out
}

// A grant that lets demo-app's gate list pods in factory, the first
// namespace of the first other project, is found after the reconcile: the
// gate's bindings to view go in both of its namespaces, and one card asks
// on the project's repository, naming the question and the namespace and
// saying both facts, that the factory deleted its bindings and that the
// grant it did not make stands. The proof stops at that first yes. While
// the grant and the card stand, the next reconcile makes the bindings,
// cuts them again and files no second card.
func TestAGateThatCanReadAnotherProjectLosesItsBindings(t *testing.T) {
	r := newRegisterRig(t, registerDemoFile(""))
	r.register(t)
	bound := map[string][]string{"demo-staging": {"factory-gate"}, "demo-prod": {"factory-gate"}}
	if got := r.bindings(t, "view"); !reflect.DeepEqual(got, bound) {
		t.Fatalf("view is bound in %v before the grant, want the gate's two bindings", got)
	}
	r.kube.Allow(gateUser("demo-app"), "list", "pods", "factory")
	asked := len(reviews(t, r))
	r.log.Reset()
	if err := r.reconcile(t); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	if got := r.bindings(t, "view"); len(got) != 0 {
		t.Errorf("view is bound in %v, want nowhere: the gate that reads another project keeps a binding", got)
	}
	for _, ns := range []string{"demo-staging", "demo-prod"} {
		if !slices.Contains(r.lines(), ns+" rolebinding factory-gate: deleted") {
			t.Errorf("no line says the binding in %s went:\n%s", ns, r.log)
		}
	}
	if got := reviews(t, r)[asked:]; !reflect.DeepEqual(got, []string{gateUser("demo-app") + " list pods in factory"}) {
		t.Errorf("the questions asked = %q, want the first alone: a yes ends the proof", got)
	}
	cards := readGateCards(t, r)
	if len(cards) != 1 {
		t.Fatalf("cards of source read-gate = %+v, want one", cards)
	}
	card := cards[0]
	if card.Kind != "human" || card.Status != "waiting-agent" || card.Repository != registerRepo || card.IssueNumber != 0 ||
		!strings.HasPrefix(card.Objective, "The gate of demo-app may list pods in factory.") ||
		!strings.Contains(card.Objective, "`"+gateUser("demo-app")+"` may list pods in factory, and the answer was yes") ||
		!strings.Contains(card.Objective, "The factory deleted the gate's bindings to view. A grant the factory did not make stands until a human removes it.") ||
		strings.Contains(card.Objective, "reads nothing") {
		t.Errorf("the card = %+v\n%s", card, card.Objective)
	}

	r.log.Reset()
	asked = len(reviews(t, r))
	if err := r.reconcile(t); err != nil {
		t.Fatalf("second reconcile: %v\n%s", err, r.log)
	}
	if got := r.bindings(t, "view"); len(got) != 0 {
		t.Errorf("after the second reconcile view is bound in %v, want nowhere", got)
	}
	if got := r.lines(); !slices.Contains(got, "demo-staging rolebinding factory-gate: created") || !slices.Contains(got, "demo-staging rolebinding factory-gate: deleted") {
		t.Errorf("the second reconcile neither made nor cut the binding:\n%s", r.log)
	}
	if got := reviews(t, r)[asked:]; len(got) != 1 {
		t.Errorf("the second reconcile asked %q, want the first question alone", got)
	}
	if cards := readGateCards(t, r); len(cards) != 1 || cards[0].ID != card.ID {
		t.Errorf("cards after the second reconcile = %+v, want the one that stands", cards)
	}
}

// A gate that answers no to every question keeps its bindings, files no
// card and leaves the reconcile settled. Asked for the gate's account:
// list pods in the first namespace of the first other project, the code
// project's factory, get secrets in each of the project's namespaces and
// create deployments in the first, and nothing else.
func TestAGateThatOnlyReadsPassesItsCheck(t *testing.T) {
	r := newRegisterRig(t, registerDemoFile(""))
	r.register(t)
	r.mainCommitted(t)
	asked := len(reviews(t, r))
	r.log.Reset()
	if err := r.reconcile(t); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	want := []string{gateUser("demo-app") + " list pods in factory", gateUser("demo-app") + " get secrets in demo-staging",
		gateUser("demo-app") + " get secrets in demo-prod", gateUser("demo-app") + " create deployments.apps in demo-staging"}
	if got := reviews(t, r)[asked:]; !reflect.DeepEqual(got, want) {
		t.Errorf("the questions asked = %q,\nwant %q", got, want)
	}
	if got := r.bindings(t, "view"); !reflect.DeepEqual(got, map[string][]string{"demo-staging": {"factory-gate"}, "demo-prod": {"factory-gate"}}) {
		t.Errorf("view is bound in %v, want the gate's two bindings", got)
	}
	if cards := readGateCards(t, r); len(cards) != 0 {
		t.Errorf("cards of source read-gate = %+v, want none", cards)
	}
	r.wantSettled(t)
}

// The factory's gate is proven from each seed project's reconcile, which
// reads the cluster alone: the account asked about is the one in the
// factory's gate namespace, the other project is the first whose gate is
// not the factory's, since the seed projects share it, and a yes deletes
// nothing: the bindings stand, and one card asks on the seed project's
// repository.
func TestTheFactorysGateFilesACardAloneWhenItReadsASecret(t *testing.T) {
	r := newRegisterRig(t, registerDemoFile(""))
	r.forge.AddRepo("sf/ai-software-factory-code", map[string]string{"README.md": "the factory\n"})
	r.forge.Grant("sf/ai-software-factory-code", r.forge.BotUser, "write")
	r.forge.Grant("sf/ai-software-factory-code", projectsUser, "read")
	r.reg.Forgejo.Seeded = map[string]string{"forgejo-ci-registrar": projectsToken}
	const binding = "/apis/rbac.authorization.k8s.io/v1/namespaces/factory/rolebindings/factory-gate"
	r.kube.Put(binding, `{"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"ClusterRole","name":"view"}}`)
	r.kube.Allow(gateUser("factory"), "get", "secrets", "factory")
	p, ok, err := r.store.Project(t.Context(), "ai-software-factory-code")
	if err != nil || !ok {
		t.Fatalf("the code project's row: %v, %v", ok, err)
	}
	r.log.Reset()
	if err := r.reg.Reconcile(t.Context(), p); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	for _, q := range r.kube.Requests() {
		if q.Method != http.MethodGet && q.Path != subjectAccessReviews {
			t.Errorf("the seed's reconcile wrote to the cluster: %s %s", q.Method, q.Path)
		}
	}
	if _, ok := r.kube.Object(binding); !ok {
		t.Error("the factory gate's binding went: a seed project deletes nothing")
	}
	want := []string{gateUser("factory") + " list pods in demo-staging", gateUser("factory") + " get secrets in factory"}
	if got := reviews(t, r); !reflect.DeepEqual(got, want) {
		t.Errorf("the questions asked = %q,\nwant %q", got, want)
	}
	cards := readGateCards(t, r)
	if len(cards) != 1 || cards[0].Kind != "human" || cards[0].Repository != "sf/ai-software-factory-code" ||
		!strings.HasPrefix(cards[0].Objective, "The gate of factory may get secrets in factory.") ||
		!strings.Contains(cards[0].Objective, "bindings to view are the infrastructure repository's. A grant the factory did not make stands until a human removes it.") ||
		strings.Contains(cards[0].Objective, "deleted") {
		t.Fatalf("cards of source read-gate = %+v, want one on the code project's repository naming the question and the grant that stands", cards)
	}
	if !strings.Contains(r.log.String(), "project ai-software-factory-code: gate check get secrets in factory: yes: card "+cards[0].ID) {
		t.Errorf("no line says the gate reads a Secret:\n%s", r.log)
	}
}
