package projects

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// checkGate proves, once the reconcile made or read the gate of p, that
// the cut holds: it asks the API server, as kubectl auth can-i does,
// whether the gate's account may list pods in a namespace of another
// project, read a Secret in each of the project's namespaces and create a
// Deployment in the first, and each answer must be no. The check reads
// the cluster alone. A yes on a customer project's gate deletes the
// bindings to view that the factory made in the project's namespaces. A
// grant the factory did not make stands until a human removes it, and the
// next reconcile makes the bindings again and asks once more. For both
// kinds one human card asks on the project's repository, naming the
// question and the namespace, while none stands. The proof stops at the
// first yes. The answer is the error that stopped the check itself, which
// its line logged; a gate not made yet (a project not registered) is not
// asked.
func (run *reconcileRun) checkGate(ctx context.Context, p kernel.Project) error {
	if p.Objects != policy.ObjectsSeed && !p.Minted() {
		return nil
	}
	user := "system:serviceaccount:" + kernel.GateNamespace(p.GateName()) + ":gate"
	other, err := anotherProject(ctx, p, run.r.Store)
	if run.fail("gate check", err) {
		return err
	}
	var questions []gateQuestion
	if other != "" {
		questions = append(questions, gateQuestion{"list", "pods", other})
	}
	for _, ns := range p.Namespaces {
		questions = append(questions, gateQuestion{"get", "secrets", ns})
	}
	if len(p.Namespaces) > 0 {
		questions = append(questions, gateQuestion{"create", "deployments.apps", p.Namespaces[0]})
	}
	for _, q := range questions {
		yes, err := run.r.Kube.CanI(ctx, user, q.verb, q.resource, q.namespace)
		if run.fail("gate check "+q.String(), err) {
			return err
		}
		if !yes {
			continue
		}
		if p.Objects != policy.ObjectsSeed {
			const rbac = "/apis/rbac.authorization.k8s.io/v1/namespaces/"
			for _, ns := range p.Namespaces {
				run.dropGateBinding(ctx, rbac, ns)
			}
		}
		run.line("gate check "+q.String(), kube.Change("yes: "+run.fileReadGate(ctx, p, user, q)))
		return nil
	}
	return nil
}

// gateQuestion is one question of the proof: may the gate's account verb
// resource in namespace.
type gateQuestion struct{ verb, resource, namespace string }

func (q gateQuestion) String() string { return q.verb + " " + q.resource + " in " + q.namespace }

// anotherProject is the first namespace of the first other project of the
// configuration, by name, whose gate is not p's: the seed projects share
// the factory's gate, so to them a customer project alone is another
// project. "" when no such project lists a namespace.
func anotherProject(ctx context.Context, p kernel.Project, store ProjectStore) (string, error) {
	ps, err := store.Projects(ctx)
	if err != nil {
		return "", err
	}
	slices.SortFunc(ps, func(a, b kernel.Project) int { return cmp.Compare(a.Name, b.Name) })
	for _, other := range ps {
		if other.File && other.Name != p.Name && other.GateName() != p.GateName() && len(other.Namespaces) > 0 {
			return other.Namespaces[0], nil
		}
	}
	return "", nil
}

// fileReadGate files the card of a yes on q on the project's repository,
// source read-gate, unless a card of the source stands there: one card
// asks at a time, and the reconcile after its end files a new one while
// the answer is still yes. The answer is what became of the card.
func (run *reconcileRun) fileReadGate(ctx context.Context, p kernel.Project, user string, q gateQuestion) string {
	if run.r.Cards == nil {
		return "no card filed, the registrar has no store of cards"
	}
	card, stands, err := run.r.Cards.ChainCard(ctx, p.Repo().String(), kernel.SourceReadGate)
	if run.fail("gate check "+q.String(), err) {
		return "the card was not filed"
	}
	if stands && !kernel.Final(card.Status) {
		return "card " + card.ID + " stands"
	}
	t, err := factoryd.EscalateToHuman(ctx, run.r.Cards, run.r.Forgejo, p.Repo(),
		ReadGateQuestion(p, user, q.verb, q.resource, q.namespace, p.Objects != policy.ObjectsSeed), "factoryd", kernel.Task{Source: kernel.SourceReadGate})
	if run.fail("gate check "+q.String(), err) {
		return "the card was not filed"
	}
	return "card " + t.ID + " asks"
}

// ReadGateQuestion is the card of a gate whose account user answered yes
// to the question of verb resource in namespace: what the factory asked
// and heard, where a grant nobody made on purpose hides, and what the
// factory did about it. The card says both facts: with cut, that the
// factory deleted the gate's bindings to view, and that a grant the
// factory did not make stands until a human removes it, since the cut
// takes none of those.
func ReadGateQuestion(p kernel.Project, user, verb, resource, namespace string, cut bool) cases.HumanQuestion {
	q := gateQuestion{verb, resource, namespace}
	b := cases.SourceBriefs[kernel.SourceReadGate](cases.BriefFacts{Name: p.GateName(), Of: q.String()})
	did := "The gate's bindings to view are the infrastructure repository's."
	if cut {
		did = "The factory deleted the gate's bindings to view."
	}
	return cases.HumanQuestion{
		Ask: b.Title,
		Why: b.Why,
		Info: fmt.Sprintf("After the reconcile of %s the factory asked the API server whether `%s` may %s, and the answer was yes.\n\n"+
			"Look for a `RoleBinding` or a `ClusterRoleBinding` of that account, or of the groups `system:serviceaccounts` and `system:authenticated`, "+
			"that the factory did not make, or for a change to the `view` ClusterRole, and remove it.\n\n%s A grant the factory did not make stands until a human removes it.",
			p.Name, user, q, did),
		Choices:  factoryd.HumanDoneChoices,
		Happened: fmt.Sprintf("The gate of %s may %s.", p.GateName(), q),
		Waits:    "Nothing changes until the grant is gone: each reconcile proves the gate again.",
		Check:    "Closes the card. The factory asks the question again at the gate's next reconcile and files a new card if the answer is still yes.",
	}
}
