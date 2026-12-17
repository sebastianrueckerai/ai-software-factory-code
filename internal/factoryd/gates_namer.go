package factoryd

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// Plan names: every plan carries a short name a person reads at a
// glance — the child card's plan chip, the approval header, the find
// box — written when the plan's first revision files. The small model
// proposes; code decides. The answer ladder holds the name to its bound,
// cutting it at its cap at last, and to a plan's name (NameAnswer.Faults): one
// line, 3 runes at least, none of the project's other open plans' names;
// a name that does not hold is refused on the ladder's rungs. When no
// answer holds, the plan stays unnamed and shows its title, and the next
// start names it again. Naming never fails and never blocks a filing.

// planNameMin and planNameAccept bound a name: three runes at least after
// normalization, thirty-two at most. planNameMax, twenty-four, is the cap
// the model is told and the ladder's last cut — a chip, not a sentence; a
// name a little over it passes as it is, so naming stays on small.
const (
	planNameMin    = 3
	planNameMax    = 24
	planNameAccept = 32
)

// recordWindow bounds the write of a name.
const recordWindow = 10 * time.Second

// nameFactsBytes bounds each fact a naming ask carries.
const nameFactsBytes = 600

// NameStore is what the namer reads and writes.
type NameStore interface {
	// OpenPlanNames are the names of the project's open plans, every
	// one but the plan being named: what a new name must not repeat.
	OpenPlanNames(ctx context.Context, projectID, excludeID string) ([]string, error)
	// SetPlanName records the plan's short name.
	SetPlanName(ctx context.Context, id, name string) error
	// UnnamedOpenPlans are the open plans that hold no name yet.
	UnnamedOpenPlans(ctx context.Context) ([]kernel.Task, error)
	// PlanRevision reads revision n of plan id, the newest for 0.
	PlanRevision(ctx context.Context, id string, n int) (plans.PlanRevision, bool, error)
	// the repair card of a name no rung gave (FileAnswerRepair)
	AnswerRepairStore
}

// Namer names a project's plans.
type Namer struct {
	Store   NameStore
	Model   *SupervisorModel
	Current func() policy.Version
}

// Name names t's plan and records the name. An ask that failed once more
// on its rung, or one no rung of the ladder made a name, is not asked
// again, as a filing never waits on a broken gateway. Each is logged, and the latter files the step's
// repair card (FileAnswerRepair). The return is the name, "" when no
// answer held.
func (n *Namer) Name(ctx context.Context, t kernel.Task, title, outcome, summary string) string {
	taken, err := n.Store.OpenPlanNames(ctx, t.Repository, t.ID)
	if err != nil {
		log.Printf("names: open plans of %s: %v", t.Repository, err)
		taken = nil
	}
	v := n.Current()
	alias := v.Document.FactoryModel(t.RequiredCapabilities, policy.PurposeTitle)
	system, err := prompts.Build("plan-namer", "")
	if err != nil {
		log.Printf("names: %v", err)
		return ""
	}
	answer, _, err := ChatAnswer[NameAnswer](ctx, n.Model, t.ID, alias, v.Document.Limits.SupervisorTimeout, system, namingAsk{NameFacts(title, outcome, summary, taken), taken})
	if err != nil {
		log.Printf("names: plan %s: %v", t.ID, err)
		FileAnswerRepair(ctx, n.Store, t, err, "each plan keeps its title as its name")
		return ""
	}
	name := SingleSpaced(answer.Name)
	n.record(ctx, t, name)
	return name
}

// NameOpenPlans names the open plans this build inherits, once at
// startup, from each plan's newest revision. A plan with no revision yet
// is skipped: it is named when its first revision files. A revision that
// does not read still names the plan, by its issue title alone. A store
// error stops the sweep and the next start retries. The return is the
// count named.
func (n *Namer) NameOpenPlans(ctx context.Context) int {
	unnamed, err := n.Store.UnnamedOpenPlans(ctx)
	if err != nil {
		log.Printf("names: open plans without a name: %v", err)
		return 0
	}
	named := 0
	defer func() { log.Printf("names: %d open plans named", named) }()
	for _, t := range unnamed {
		if ctx.Err() != nil {
			return named
		}
		rev, filed, err := n.Store.PlanRevision(ctx, t.ID, 0)
		if err != nil {
			log.Printf("names: revision of %s: %v", t.ID, err)
			return named
		}
		if !filed {
			continue
		}
		var p plans.Plan
		var outcome string
		if json.Unmarshal(rev.Plan, &p) == nil && p.Spec != nil {
			outcome = p.Spec.Outcome
		}
		if n.Name(ctx, t, brief.CardTitle(t), outcome, p.Summary) != "" {
			named++
		}
	}
	return named
}

// record stores the plan's name; a store that refuses it leaves the
// plan nameless for the next sweep, never an error for the filing.
func (n *Namer) record(ctx context.Context, t kernel.Task, name string) {
	// the write has a window of its own: the asks may have spent the
	// caller's whole budget
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordWindow)
	defer cancel()
	if err := n.Store.SetPlanName(ctx, t.ID, name); err != nil {
		log.Printf("names: plan %s of %s: %v", t.ID, t.Repository, err)
	}
}

// namingAsk is the naming ask: facts, its user message, and taken, the
// names of the project's other open plans, which its answer must not
// repeat (NameAnswer.Faults).
type namingAsk struct {
	facts string
	taken []string
}

func (a namingAsk) MarshalJSON() ([]byte, error) { return json.Marshal(a.facts) }

// NameFacts is the naming ask's user message: the facts that name the
// plan, and the names taken.
func NameFacts(title, outcome, summary string, taken []string) string {
	var b strings.Builder
	b.WriteString("Issue title: " + textutil.Truncate(title, nameFactsBytes))
	b.WriteString("\nSpec outcome: " + textutil.Truncate(outcome, nameFactsBytes))
	b.WriteString("\nSummary: " + textutil.Truncate(summary, nameFactsBytes))
	if len(taken) > 0 {
		b.WriteString("\nAlready taken by other open plans: " + strings.Join(taken, ", "))
	}
	return b.String()
}

// SingleSpaced is s as a plan keeps it for its name: single-spaced words.
func SingleSpaced(s string) string { return strings.Join(strings.Fields(s), " ") }

// planNameFault is what keeps s from naming a plan, "" for nothing: a
// control or format character, a newline or a bidi override among them,
// which shrinking would cut into gibberish; under planNameMin runes once
// single-spaced, the blank name the schema's own fault; or,
// case-insensitively, a name of taken.
func planNameFault(s string, taken []string) string {
	name := SingleSpaced(s)
	n := utf8.RuneCountInString(name)
	switch {
	case strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }):
		return "holds a control or format character"
	case n > 0 && n < planNameMin:
		return fmt.Sprintf("%d characters, at least %d", n, planNameMin)
	case slices.ContainsFunc(taken, func(o string) bool { return strings.EqualFold(name, o) }):
		return name + " is the name of another open plan"
	}
	return ""
}
