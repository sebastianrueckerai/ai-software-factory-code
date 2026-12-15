package freeze_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
)

// A refused call counts as the cap reached at 49.98 EUR of 50, since the gateway refuses before
// the ledger meets the cap, and files the cap's card once: the card names the spend and the
// refusal and links the month_eur line (line 7), labelled for a human, waiting on one, on the
// configuration repository.
func TestARefusedCallBelowTheCapFilesTheCapCardOnce(t *testing.T) {
	r := newMonthRig(t, 50)
	m := r.month
	r.spend(49.98, time.Now())
	r.refuse(capRefusal, r.start.Add(time.Second))
	r.mustCheck()
	r.mustCheck()
	r.wantAlerts(m+"/50", m+"/80", m+"/100/50")
	if n := r.issueCount(); n != 1 {
		t.Fatalf("issues = %d, want 1", n)
	}
	is := r.f.Issue(capRepo, 1)
	text := is.Title + "\n\n" + is.Body
	for _, want := range []string{"This month's spending reached the factory's limit of 50.00 EUR\n\n",
		"49.98 EUR of the cap of 50.00 EUR",
		"https://git.example/" + capRepo + "/src/commit/" + r.sha + "/factory/policy.yaml#L7",
		"The gateway refuses every further call until the month ends, a human resets the month's count in the console's status panel, or the cap is raised by a commit.",
		"The newest refusal:\n\n```\n" + capRefusal + "\n```"} {
		if !strings.Contains(text, want) {
			t.Errorf("issue lacks %q:\n%s", want, text)
		}
	}
	if got := strings.Join(is.Labels, ","); got != "human,state/waiting-human" {
		t.Errorf("labels = %q", got)
	}
	c := r.card(m + "/100/50")
	if c.Kind != "human" || c.Status != "waiting-human" || c.Source != kernel.SourceMonthCap || c.Repository != capRepo || c.IssueNumber != 1 {
		t.Fatalf("card = %+v", c)
	}
}

// The card of LiteLLM's outer guard, which refused at 500 EUR under a cap of 600, tells the
// human to raise max_budget, not the cap, and links the helmrelease. The refusal is shown with
// its credentials masked.
func TestTheOuterGuardsCardSaysToRaiseMaxBudgetAndMasksTheRefusal(t *testing.T) {
	r := newMonthRig(t, 600)
	r.alarm.Scrub = redact.New("hunter2hunter2")
	r.spend(500, time.Now())
	r.refuse(gateway.ProxyBudgetRefusal+"Budget has been exceeded! https://user:pass@litellm.example/v1 Authorization: Bearer abc123def456 key hunter2hunter2", r.start.Add(time.Second))
	r.mustCheck()
	if n := r.issueCount(); n != 1 {
		t.Fatalf("issues = %d, want 1", n)
	}
	body := r.issueText(1)
	for _, want := range []string{"LiteLLM's outer guard refused model calls at 500.00 EUR, below the month cap of 600.00 EUR\n\n",
		"Raise `max_budget` in k8s/platform/litellm/helmrelease.yaml", "600.00 EUR (`budget.month_eur`)", "1.25 times",
		"scripts/budget-backstop-check", "USD counter ran ahead of the ledger",
		"https://git.example/" + capRepo + "/src/commit/" + r.sha + "/k8s/platform/litellm/helmrelease.yaml"} {
		if !strings.Contains(body, want) {
			t.Errorf("issue lacks %q:\n%s", want, body)
		}
	}
	for _, secret := range []string{"hunter2hunter2", "user:pass", "abc123def456"} {
		if strings.Contains(body, secret) {
			t.Errorf("issue shows %q:\n%s", secret, body)
		}
	}
}
