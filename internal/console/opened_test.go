package console

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"golang.org/x/net/html"
)

// openedOf is the opened card of drawer body: its article.
func openedOf(t *testing.T, body string) *html.Node {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	var out []*html.Node
	for n := range doc.Descendants() {
		if n.Type == html.ElementNode && n.Data == "article" && hasClass(n, "opened") {
			out = append(out, n)
		}
	}
	if len(out) != 1 {
		t.Fatalf("the drawer holds %d opened cards:\n%s", len(out), body)
	}
	return out[0]
}

// answerPost is an answer's form on the opened card as its send posts
// it: where, the values it opens with (its hidden inputs and its fields'
// defaults), the column it moves the card to, and its button's label.
type answerPost struct {
	Action, To, Label string
	Values            url.Values
}

// answerForm is the form of answer key on drawer body.
func answerForm(t *testing.T, body, key string) answerPost {
	t.Helper()
	o := openedOf(t, body)
	for n := range o.Descendants() {
		if n.Type != html.ElementNode || n.Data != "form" || htmlAttr(n, "data-answer") != key {
			continue
		}
		p := answerPost{Action: htmlAttr(n, "action"), To: htmlAttr(n, "data-to"), Values: url.Values{}}
		for f := range n.Descendants() {
			if f.Type != html.ElementNode {
				continue
			}
			if hasClass(f, "pick") {
				p.Label = nodeText(f)
			}
			name := htmlAttr(f, "name")
			switch {
			case name == "":
			case f.Data == "input" && (htmlAttr(f, "type") == "checkbox" || htmlAttr(f, "type") == "radio"):
				if slices.ContainsFunc(f.Attr, func(a html.Attribute) bool { return a.Key == "checked" }) {
					p.Values.Add(name, htmlAttr(f, "value"))
				}
			case f.Data == "input":
				p.Values.Add(name, htmlAttr(f, "value"))
			case f.Data == "textarea":
				p.Values.Add(name, nodeText(f))
			case f.Data == "select":
				for op := range f.Descendants() {
					if op.Type == html.ElementNode && op.Data == "option" && slices.ContainsFunc(op.Attr, func(a html.Attribute) bool { return a.Key == "selected" }) {
						p.Values.Add(name, htmlAttr(op, "value"))
					}
				}
			}
		}
		return p
	}
	t.Fatalf("the opened card holds no answer %q:\n%s", key, body)
	return answerPost{}
}

// One send posts the answer, its fields and its note together. "Clear the audit's findings"
// opens its boxes and its reason, and the send carries the ticked findings and the reason to
// Act as one answer.
func TestOneSendPostsAnswerFieldsAndNote(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	cappedCard(r, t)
	two := []string{"secrets at rig_test.go:71", "loopback endpoint at rig_test.go:64"}
	seatAsk(r, "t-e", factoryd.CaseGateStop, roomyFacts(func(f *factoryd.CaseFacts) {
		f.Head, f.FindingTexts = "h2", map[string]string{}
		for _, text := range append(two, "test-only credential at rig_test.go:41") {
			id := factoryd.FindingID(text)
			f.Findings, f.AuditFindings, f.AuditConfirmable, f.FindingTexts[id] = append(f.Findings, id), append(f.AuditFindings, id), append(f.AuditConfirmable, id), text
		}
	}))
	body := drawer(t, r, ck, "t-e", "overview")
	clear := answerForm(t, body, factoryd.ActConfirmAudit)
	action, values := clear.Action, clear.Values
	if action != "/tasks/t-e/resolve" || values.Get("action") != factoryd.ActConfirmAudit || values.Get("case_id") != "1" {
		t.Fatalf("the answer posts to %q with %v, want the case's resolve", action, values)
	}
	if values.Has("confirm_audit.findings") || values.Get("confirm_audit.note") != "" {
		t.Fatalf("the clearing opens with %v, want no box ticked and no reason", values)
	}
	ids := []string{factoryd.FindingID(two[0]), factoryd.FindingID(two[1])}
	values["confirm_audit.findings"] = ids
	values.Set("confirm_audit.note", "The rig's fakes.")
	if rec := r.do(post(action, values), ck); rec.Code != http.StatusSeeOther {
		t.Fatalf("the send = %d: %s", rec.Code, rec.Body)
	}
	got, _ := actedOnce(t, r)
	if got.Res.Action != factoryd.ActConfirmAudit || got.Res.Args["findings"] != strings.Join(ids, "\n") || got.Res.Note != "The rig's fakes." {
		t.Fatalf("Act took %+v, want the two ticked findings and the reason in one answer", got.Res)
	}
}

// A card that holds answers its run has not taken says so, and its
// answers in the human's own words wait: "Answer in my words" shows
// disabled, while the answers that end or hold the card stay.
func TestPendingAnswersHoldTheOwnWords(t *testing.T) {
	r := newRig(t)
	r.tasks.tasks = []factoryd.BoardTask{{Task: kernel.Task{ID: "t-q", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 15,
		Objective: "add the feed"}, AnswersPending: 1}}
	seatAsk(r, "t-q", factoryd.CaseAgentEscalate, roomyFacts(func(f *factoryd.CaseFacts) { f.Attempts = 1 }))
	r.openCases["t-q"][0].Problem = factoryd.AgentAsks + "Which port does the feed use?"
	ck, _ := r.loggedIn(t)
	body := drawer(t, r, ck, "t-q", "overview")
	ask := askBlockOf(t, body)
	if !strings.Contains(body, `<p class="o-sent liveness" role="status">This card holds answers its run has not taken.`) ||
		!strings.Contains(ask, `<button type="button" class="pick" disabled>Answer in my words</button>`) || strings.Contains(ask, `data-answer="continue/own_words"`) {
		t.Errorf("a card with pending answers offers its own words:\n%s", ask)
	}
	for _, key := range []string{factoryd.ActNote, factoryd.ActClose} {
		if !strings.Contains(ask, `data-answer="`+key+`"`) {
			t.Errorf("a card with pending answers lost %s:\n%s", key, ask)
		}
	}
}

// A waiting card whose cases could not be read says the read failed, not
// that its answer is on its way.
func TestAFailedCaseReadSaysSo(t *testing.T) {
	r := newRig(t)
	r.tasks.tasks = []factoryd.BoardTask{{Task: kernel.Task{ID: "t-q", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 15,
		Objective: "add the feed"}}}
	r.c.cfg.CaseDesk = func(context.Context, string) (factoryd.CaseDesk, error) {
		return factoryd.CaseDesk{}, errors.New("the store did not answer")
	}
	ck, _ := r.loggedIn(t)
	body := drawer(t, r, ck, "t-q", "overview")
	if strings.Contains(body, "on its way") || !strings.Contains(body, "The cases could not be read: the store did not answer. Reload the board.") {
		t.Errorf("the opened card of a failed case read:\n%s", body)
	}
}
