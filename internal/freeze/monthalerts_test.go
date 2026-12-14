package freeze_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
)

// Under a cap of 50 EUR the month's spend raises one alert at 50 percent (25 EUR) and one at
// 80 percent (40 EUR), each once however often it is checked, and files no card below the cap.
func TestTheMonthsSpendRaisesAnAlertAtFiftyAndAtEightyPercentOnceEach(t *testing.T) {
	r := newMonthRig(t, 50)
	m := r.month
	step := func(eur float64, want ...string) {
		t.Helper()
		r.spend(eur, time.Now())
		r.mustCheck()
		r.mustCheck()
		r.wantAlerts(want...)
	}
	step(24.99)
	step(0.01, m+"/50")
	step(14.99, m+"/50")
	step(0.01, m+"/50", m+"/80")
	step(9.9, m+"/50", m+"/80")
	if n := r.issueCount(); n != 0 {
		t.Fatalf("issues = %d under the cap, want 0", n)
	}
}

// A cap of 0 stops all spend by design: a spend and a refusal under it raise no alert and file no card.
func TestACapOfZeroRaisesNothing(t *testing.T) {
	r := newMonthRig(t, 0)
	r.spend(3, time.Now())
	r.refuse(capRefusal, r.start.Add(time.Second))
	r.mustCheck()
	if got, n := r.alerts(), r.issueCount(); len(got) != 0 || n != 0 {
		t.Fatalf("alerts %v, issues %d, want none", got, n)
	}
}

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

// At 50 EUR spent, with no refusal, the cap is reached by the ledger alone.
func TestTheLedgerAtTheCapFilesTheCapCard(t *testing.T) {
	r := newMonthRig(t, 50)
	r.spend(50, time.Now())
	r.mustCheck()
	r.wantAlerts(r.month+"/50", r.month+"/80", r.month+"/100/50")
	if c := r.card(r.month + "/100/50"); c.Status != "waiting-human" || r.issueCount() != 1 {
		t.Fatalf("card %+v, issues %d", c, r.issueCount())
	}
}

// A refusal made within the 30 seconds after a policy version activated is the old version's:
// it raises no cap alert. One made after them counts.
func TestARefusalCountsOnlyOnceTheGatewayEnforcedTheVersionInForce(t *testing.T) {
	for _, c := range []struct {
		after time.Duration
		want  []string
	}{
		{10 * time.Second, []string{"/50", "/80"}},
		{40 * time.Second, []string{"/50", "/80", "/100/600"}},
	} {
		r := newMonthRig(t, 600)
		activated := r.start.Add(time.Second)
		r.version(5, 600, activated)
		r.spend(543.9, time.Now())
		r.refuse(capRefusal, activated.Add(c.after))
		r.mustCheck()
		var want []string
		for _, w := range c.want {
			want = append(want, r.month+w)
		}
		if got := r.alerts(); strings.Join(got, " ") != strings.Join(want, " ") {
			t.Fatalf("refusal %s after the activation: alerts %v, want %v", c.after, got, want)
		}
	}
}

// A card whose task row failed is not lost: its issue stays open, the next check finds it by
// its title and takes it on, and a third check files nothing more. One issue, one task, one alert
// linked to it.
func TestACardWhoseTaskRowFailedIsFiledOnceAtTheNextCheck(t *testing.T) {
	r := newMonthRig(t, 50)
	r.book.fail = 1
	r.spend(50.2, time.Now())
	if err := r.check(); err == nil {
		t.Fatal("a failed task row raised nothing")
	}
	r.mustCheck()
	r.mustCheck()
	if n := r.issueCount(); n != 1 {
		t.Fatalf("issues = %d, want 1", n)
	}
	c := r.card(r.month + "/100/50")
	a, _, _ := r.s.AlertByFingerprint(context.Background(), factoryd.AlertMonthCap, r.month+"/100/50")
	if c.IssueNumber != 1 || c.Source != kernel.SourceMonthCap || c.Status != "waiting-human" || a.Detail["issue"] != float64(1) {
		t.Fatalf("card %+v, alert detail %v", c, a.Detail)
	}
	if got := strings.Join(r.f.Issue(capRepo, 1).Labels, ","); got != "human,state/waiting-human" {
		t.Errorf("labels = %q", got)
	}
	r.wantAsked(c)
	if got := len(waiting(t, r.s)); got != 1 {
		t.Fatalf("waiting cards = %d, want 1", got)
	}
}

// A cap card the Forgejo refuses to open raises an error at that check and is filed at the next,
// the alert kept.
func TestACardForgejoRefusesToOpenIsFiledAtTheNextCheck(t *testing.T) {
	r := newMonthRig(t, 50)
	r.spend(50, time.Now())
	r.fault.set(500, on("POST", "/issues"))
	if err := r.check(); err == nil {
		t.Fatal("a failed filing raised nothing")
	}
	r.wantAlerts(r.month+"/50", r.month+"/80", r.month+"/100/50")
	r.fault.set(0, nil)
	r.mustCheck()
	r.mustCheck()
	c := r.card(r.month + "/100/50")
	if c.Status != "waiting-human" || r.issueCount() != 1 {
		t.Fatalf("card %+v, issues %d", c, r.issueCount())
	}
	r.wantAsked(c)
}

// A policy file with no month_eur line cannot be linked: the check fails and says which file.
func TestAPolicyWithNoMonthEurLineFilesNoCard(t *testing.T) {
	r := newMonthRig(t, 50)
	r.sha = r.f.Commit(capRepo, "main", "policy without the cap", map[string]string{"factory/policy.yaml": "version: 1\n"})
	r.spend(50, time.Now())
	err := r.check()
	if err == nil || !strings.Contains(err.Error(), "has no month_eur line") {
		t.Fatalf("check = %v, want the missing line", err)
	}
	if n := r.issueCount(); n != 0 {
		t.Fatalf("issues = %d, want 0", n)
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

// The outer guard's refusal at the cap itself (600 EUR of 600) is the cap's card, not the guard's.
func TestTheOuterGuardsRefusalAtTheCapIsTheCapCard(t *testing.T) {
	r := newMonthRig(t, 600)
	r.spend(600, time.Now())
	r.refuse(gateway.ProxyBudgetRefusal+"Budget has been exceeded! Current cost: 600.1, Max budget: 600", r.start.Add(time.Second))
	r.mustCheck()
	body := r.issueText(1)
	if r.issueCount() != 1 || !strings.Contains(body, "This month's spending reached the factory's limit of 600.00 EUR") || strings.Contains(body, "Raise `max_budget`") {
		t.Fatalf("issues %d:\n%s", r.issueCount(), body)
	}
}

// The newest refusal decides the card's text: a filing that failed after the outer guard's
// refusal and is filed after the gateway's own refusal reads as the cap's card.
func TestTheNewestRefusalDecidesTheCardsText(t *testing.T) {
	r := newMonthRig(t, 600)
	r.spend(500, time.Now())
	r.refuse(gateway.ProxyBudgetRefusal+"Budget has been exceeded!", r.start.Add(time.Second))
	r.fault.set(500, on("POST", "/issues"))
	if err := r.check(); err == nil {
		t.Fatal("a failed filing raised nothing")
	}
	r.fault.set(0, nil)
	r.refuse(capRefusal, r.start.Add(2*time.Second))
	r.mustCheck()
	body := r.issueText(1)
	if r.issueCount() != 1 || !strings.Contains(body, "This month's spending reached the factory's limit") || strings.Contains(body, "max_budget") ||
		!strings.Contains(body, "```\n"+capRefusal+"\n```") {
		t.Fatalf("issues %d:\n%s", r.issueCount(), body)
	}
}
