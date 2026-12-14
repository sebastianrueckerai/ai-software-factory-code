package roll_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// Each source that Go code files a card for has a brief whose title names
// the card's subject; the title is what a human reads on the board.
func TestEachSourcesBriefTitleNamesItsSubject(t *testing.T) {
	cases := []struct {
		source string
		facts  factoryd.BriefFacts
		title  string
	}{
		{policy.SourceToolRequest, factoryd.BriefFacts{Name: "ripgrep", Of: "sandbox-base"}, "Add ripgrep to the image sandbox-base"},
		{kernel.SourceRoll, factoryd.BriefFacts{Name: "factoryd, gateway"}, "Deploy the new images factoryd, gateway"},
		{kernel.SourceRollRefused, factoryd.BriefFacts{Name: "gateway"}, "Fix the signing of the images gateway, then close this card"},
		{kernel.SourceRollFailed, factoryd.BriefFacts{Name: "3"}, "3 rolls failed since the last one merged. Try the roll again?"},
		{kernel.SourceMainFix, factoryd.BriefFacts{Name: "lint"}, "Fix the failing check lint on main"},
		{kernel.SourceMainFix, factoryd.BriefFacts{Name: "lint, test"}, "Fix the failing checks lint, test on main"},
		{kernel.SourceRerun, factoryd.BriefFacts{Name: "test"}, "Re-run the check test on main after a lost runner"},
		{kernel.SourceStillRed, factoryd.BriefFacts{}, "Fix main by hand or revert the change, as main stays red after its remedy merged"},
		{kernel.SourceRevert, factoryd.BriefFacts{}, "Revert the change that turned main red"},
		{kernel.SourceGroupRevert, factoryd.BriefFacts{Name: "Billing"}, "Revert plan Billing from main"},
		{kernel.SourceChainRepair, factoryd.BriefFacts{Name: "sf/code"}, "Repair the deploy chain of sf/code"},
		{kernel.SourceChainStall, factoryd.BriefFacts{Name: "sf/code"}, "The deploy chain of sf/code stalled. How should it go on?"},
		{kernel.SourceAlert, factoryd.BriefFacts{Name: "HighLatency", Of: "gateway"}, "Look into the alert HighLatency on gateway"},
		{kernel.SourceGitHubSync, factoryd.BriefFacts{Name: "demo"}, "Bring in the changes from GitHub for demo"},
		{kernel.SourceSchemaCopy, factoryd.BriefFacts{Name: "demo"}, "Copy the changed schemas to demo"},
		{kernel.SourceFollowFailed, factoryd.BriefFacts{Name: "kube"}, "The follow move of part kube failed. Try it again?"},
		{kernel.SourceFollow, factoryd.BriefFacts{Name: "kube"}, "Merge the follow routine's move of part kube?"},
		{kernel.SourceTemplateUpdate, factoryd.BriefFacts{Name: "web"}, "Update the project from its template web"},
		{kernel.SourceImageRemoval, factoryd.BriefFacts{Name: "old-image"}, "Remove the unused image old-image"},
		{kernel.SourceScreening, factoryd.BriefFacts{}, "Screen the issue before an agent works on it"},
		{kernel.SourceProver, factoryd.BriefFacts{}, "Write the tests that prove the plan's criteria"},
		{kernel.SourceChatBudget, factoryd.BriefFacts{Name: "2026-10"}, "The chat's budget for October is spent. Add money to it?"},
		{kernel.SourceChatBudget, factoryd.BriefFacts{Name: "garbage"}, "The chat's budget for this month is spent. Add money to it?"},
		{kernel.SourceMonthCap, factoryd.BriefFacts{Name: "50 EUR"}, "This month's spending reached the factory's limit of 50 EUR"},
		{kernel.SourceMonthCap, factoryd.BriefFacts{Name: "50 EUR", Of: "49 EUR"}, "LiteLLM's outer guard refused model calls at 49 EUR, below the month cap of 50 EUR"},
		{kernel.SourceFreezeCard, factoryd.BriefFacts{Name: "small"}, "Model calls of the small class froze at the provider's limit"},
		{kernel.SourcePlatformDeaths, factoryd.BriefFacts{}, "The platform keeps ending the factory's work. Check the nodes."},
		{kernel.SourceProviderOutage, factoryd.BriefFacts{}, "The model provider refuses the project agent's calls. Check the provider."},
		{kernel.SourceAnswerRepair, factoryd.BriefFacts{Name: "judge"}, "Fix the judge step's answers, then close this card"},
		{kernel.SourceConfig, factoryd.BriefFacts{Name: "policy.yaml"}, "Fix the rejected configuration in policy.yaml and push"},
		{kernel.SourceProductionHeld, factoryd.BriefFacts{Name: "sf/code"}, "Deploys of sf/code to production wait for an open plan. How should they go on?"},
		{kernel.SourceRoutine, factoryd.BriefFacts{Name: "Weekly docs", Of: "docs"}, "Weekly docs"},
		{kernel.SourceAdapt, factoryd.BriefFacts{Name: "Move kube", Of: "follow"}, "Move kube"},
		{kernel.SourceBump, factoryd.BriefFacts{Name: "Bump go", Of: "bump"}, "Bump go"},
	}
	for _, c := range cases {
		mk, ok := factoryd.SourceBriefs[c.source]
		if !ok {
			t.Errorf("source %q has no brief", c.source)
			continue
		}
		b := mk(c.facts)
		if b.Title != c.title {
			t.Errorf("%s %+v: title %q, want %q", c.source, c.facts, b.Title, c.title)
		}
		if strings.TrimSpace(b.Why) == "" {
			t.Errorf("%s: no why line", c.source)
		}
	}
	for source := range factoryd.SourceBriefs {
		found := false
		for _, c := range cases {
			found = found || c.source == source
		}
		if !found {
			t.Errorf("source %q has a brief the table does not name", source)
		}
	}
}

// A roll's title keeps its board line short: past seventy characters it
// counts the images instead of listing them.
func TestARollBriefCountsItsImagesWhenTheListIsTooLong(t *testing.T) {
	names := "factoryd, gateway, worker, sandbox-base, ci-runner, fake-provider, extra-one"
	b := factoryd.SourceBriefs[kernel.SourceRoll](factoryd.BriefFacts{Name: names})
	if b.Title != "Deploy the 7 new images" {
		t.Fatalf("title = %q", b.Title)
	}
}

// A routine's why line is the routine's own when it gives one, else names
// the routine.
func TestARoutineBriefTakesItsOwnWhyOrNamesTheRoutine(t *testing.T) {
	mk := factoryd.SourceBriefs[kernel.SourceRoutine]
	if got := mk(factoryd.BriefFacts{Name: "n", Of: "docs"}).Why; got != "The routine docs files this card on its schedule." {
		t.Fatalf("why = %q", got)
	}
	if got := mk(factoryd.BriefFacts{Name: "n", Of: "docs", Why: "Because."}).Why; got != "Because." {
		t.Fatalf("why = %q", got)
	}
}

// RollBrief splits a roll's summary into its title line and its body, and
// names the changed images.
func TestRollBriefSplitsTheSummaryIntoTitleAndBody(t *testing.T) {
	b := factoryd.RollBrief("roll abc1234: factoryd\n\nbody line\nmore", map[string]string{"factoryd": "sha256:aa", "gateway": "sha256:bb"})
	if b.Title != "Deploy the new images factoryd, gateway" || b.Body != "body line\nmore" {
		t.Fatalf("brief = %+v", b)
	}
}
