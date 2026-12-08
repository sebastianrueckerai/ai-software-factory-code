package console

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// cardKept ends a refusal of a chat's new_card call, which keeps the card.
const cardKept = " The card is kept. A call without `title` and `body` retries it with the fields you send laid over it."

// acceptedBrief and liveBrief are factoryd's: the brief the door accepts
// and card #2100's live title under the accepted why line and summary.
var (
	acceptedBrief = factoryd.BriefText{Title: "Narrow the close refusal to plans that hold criteria", Why: "So a plan with no criteria closes without a waiver.",
		Summary: "The console refuses to close a plan while criteria are open. This card limits the refusal to plans that hold criteria. A test closes a plan with none and one with two."}
	liveBrief = factoryd.BriefText{Title: "The doClose refusal narrowed to plans that hold criteria: the review finding answered on branch card/2084",
		Why: acceptedBrief.Why, Summary: acceptedBrief.Summary}
)

// anyRef resolves every reference: the briefs here name none.
type anyRef struct{}

func (anyRef) Issue(int) (string, string, bool) { return "", "", true }
func (anyRef) Files(path string) []string       { return []string{path} }
func (anyRef) Heading(string, string) bool      { return true }
func (anyRef) SeveralAsks(string) bool          { return false }
func (anyRef) Err() error                       { return nil }

// carriesCheck fails t unless refusal carries every line CheckBrief writes
// for b as job.
func carriesCheck(t *testing.T, refusal string, b factoryd.BriefText, job factoryd.BriefJob) {
	t.Helper()
	lines := factoryd.CheckBrief(b, job, anyRef{})
	if len(lines) == 0 {
		t.Fatalf("CheckBrief passes %+v", b)
	}
	for _, l := range lines {
		if !strings.Contains(refusal, l) {
			t.Errorf("the refusal %q lacks %q", refusal, l)
		}
	}
}

// agentCalls has the agent make calls, each tool and its args, in one
// model response of a turn of path's chat (agentRounds).
func agentCalls(t *testing.T, r *rig, g *chatGateway, path string, calls ...string) ([]string, []string) {
	t.Helper()
	return agentRounds(t, r, g, path, calls)
}

// agentRounds has the agent answer each round's calls in a model response
// of its own, in one turn of path's chat: the result of each call as the
// agent read it, "" for a call that proposed, and the proposals' tokens. A
// rare tool's call follows the tool_schema call that fetches it, whose
// result is not among the results.
func agentRounds(t *testing.T, r *rig, g *chatGateway, path string, rounds ...[]string) ([]string, []string) {
	t.Helper()
	ck, s := r.loggedIn(t)
	g.replies = nil
	for first, round := 1, 0; round < len(rounds); round++ {
		nameArgs := withFetches(rounds[round])
		g.replies = append(g.replies, []string{call(first, nameArgs...)})
		first += len(nameArgs) / 2
	}
	g.replies = append(g.replies, []string{say("ok")})
	_, events, tokens := chatPost(t, r, ck, s, path, url.Values{"message": {"file it"}})
	var results []string
	for _, e := range events {
		if rest, ok := strings.CutPrefix(e, "tool "); ok {
			var v struct{ Name, Result string }
			if err := json.Unmarshal([]byte(rest), &v); err != nil {
				t.Fatal(err)
			}
			if v.Name != ToolSchemaName {
				results = append(results, v.Result)
			}
		}
		if strings.HasPrefix(e, "proposal ") {
			results = append(results, "")
		}
	}
	return results, tokens
}

// doIt presses Do it on the proposal of token in path's chat.
func doIt(t *testing.T, r *rig, path, token string) []string {
	t.Helper()
	ck, s := r.loggedIn(t)
	_, done, _ := chatPost(t, r, ck, s, path+"/proposals/"+token, nil)
	return done
}

// jsonOf is v as JSON.
func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// filedBrief is the why line and the summary of the issue the rig filed
// last, as the intake reads them back.
func filedBrief(r *rig) (string, string) {
	body, _ := r.fg.issues[len(r.fg.issues)-1]["body"].(string)
	why, summary, _ := factoryd.ParseIssueText(body)
	return why, summary
}

// Every filing door of the console checks the brief its writer wrote: the
// live title of card #2100 comes back in the door's own channel with
// CheckBrief's words, and the accepted brief files, its issue opening
// with the why line and the summary the intake stores.
func TestEveryFilingDoorChecksTheBrief(t *testing.T) {
	type door struct {
		name string
		job  factoryd.BriefJob
		// file answers the refusal the writer read, else the why line
		// and the summary the filing stored
		file func(t *testing.T, b factoryd.BriefText) (refusal, why, summary string)
	}
	chatTool := func(tool string, args func(factoryd.BriefText) map[string]any) func(t *testing.T, b factoryd.BriefText) (string, string, string) {
		return func(t *testing.T, b factoryd.BriefText) (string, string, string) {
			r, g := newWritesRig(t)
			instructed(t, r.chat, "sf/code", "sebastian", "new_card")
			results, tokens := agentCalls(t, r, g, chatPath, tool, jsonOf(t, args(b)))
			if results[0] != "" {
				return results[0], "", ""
			}
			if done := doIt(t, r, chatPath, tokens[0]); len(r.fg.issues) == 0 {
				t.Fatalf("Do it filed no issue: %q", done)
			}
			why, summary := filedBrief(r)
			return "", why, summary
		}
	}
	newCard := func(b factoryd.BriefText) map[string]any {
		return map[string]any{"title": b.Title, "why": b.Why, "summary": b.Summary, "body": "Count the refusals.", "acceptance": []string{"A plan with none closes"},
			"track": "direct", "track_reason": "one fix", "size": "small"}
	}
	for _, d := range []door{
		{"new_card", factoryd.BriefWork, chatTool("new_card", newCard)},
		{"new_card on a case, its file_card", factoryd.BriefWork, chatTool("new_card", func(b factoryd.BriefText) map[string]any {
			args := newCard(b)
			args["task_id"] = "t-cap"
			return args
		})},
		{"answer's file_card", factoryd.BriefWork, chatTool("answer", func(b factoryd.BriefText) map[string]any {
			return map[string]any{"task_id": "t-cap", "action": factoryd.ActFileCard, "text": "the cause is elsewhere",
				"args": map[string]any{"title": b.Title, "why": b.Why, "summary": b.Summary, "body": "Count the refusals.\n\nAcceptance:\n- A plan with none closes"}}
		})},
		{"chat escalate", factoryd.BriefAsk, func(t *testing.T, b factoryd.BriefText) (string, string, string) {
			r, g := newWritesRig(t)
			instructed(t, r.chat, "sf/code", "sebastian", "escalate")
			var filed []factoryd.HumanQuestion
			r.c.cfg.Escalate = func(ctx context.Context, _ string, q factoryd.HumanQuestion, _, _ string) (int64, error) {
				if _, refused, _ := factoryd.AdmitBrief(factoryd.BriefText{Title: q.Ask, Why: q.Why}, factoryd.BriefAsk, anyRef{}, factoryd.BriefTry(ctx)); refused != nil {
					return 0, &factoryd.BriefRefusal{Lines: refused}
				}
				filed = append(filed, q)
				return 42, nil
			}
			results, _ := agentCalls(t, r, g, chatPath, "escalate", jsonOf(t, map[string]any{"ask": b.Title, "why": b.Why, "info": "i", "recommendation": "r",
				"choices": []string{"Narrow it", "Leave it"}}))
			if len(filed) == 0 {
				return results[0], "", ""
			}
			return "", filed[0].Why, ""
		}},
		{"routine file", factoryd.BriefWork, func(t *testing.T, b factoryd.BriefText) (string, string, string) {
			r, g, _, _ := routineRig(t)
			results, _ := agentCalls(t, r, g, "/projects/demo-app/chat", "routine_write", jsonOf(t, map[string]any{"name": "close-check", "title": b.Title,
				"schedule": []map[string]string{{"cron": "0 6 * * 4"}}, "files": "agent", "skill": "deps"}))
			routine := factoryd.SourceBriefs[factoryd.SourceRoutine](factoryd.BriefFacts{Name: b.Title, Of: "close-check"})
			if results[0] != "" {
				return results[0], "", ""
			}
			return "", routine.Why, routine.Summary
		}},
		{"New task form", factoryd.BriefHumanIssue, func(t *testing.T, b factoryd.BriefText) (string, string, string) {
			r, _ := newWritesRig(t)
			ck, s := r.loggedIn(t)
			rec := r.do(post("/tasks", url.Values{"csrf": {s.csrf}, "project": {"ai-software-factory-code"}, "title": {b.Title}, "why": {b.Why},
				"summary": {b.Summary}, "body": {"Count the refusals."}, "track": {"direct"}}), ck)
			if rec.Code == http.StatusBadRequest {
				return html.UnescapeString(rec.Body.String()), "", ""
			}
			why, summary := filedBrief(r)
			return "", why, summary
		}},
	} {
		t.Run(d.name, func(t *testing.T) {
			live := liveBrief
			if d.name == "routine file" {
				live = factoryd.SourceBriefs[factoryd.SourceRoutine](factoryd.BriefFacts{Name: liveBrief.Title, Of: "close-check"})
			}
			refusal, _, _ := d.file(t, liveBrief)
			carriesCheck(t, refusal, live, d.job)

			refusal, why, summary := d.file(t, acceptedBrief)
			want := [2]string{acceptedBrief.Why, acceptedBrief.Summary}
			switch d.name {
			case "chat escalate":
				want[1] = ""
			case "routine file":
				routine := factoryd.SourceBriefs[factoryd.SourceRoutine](factoryd.BriefFacts{Name: acceptedBrief.Title, Of: "close-check"})
				want = [2]string{routine.Why, routine.Summary}
			}
			if refusal != "" || [2]string{why, summary} != want {
				t.Fatalf("the accepted brief: refusal %q, stored %q, %q; want %q", refusal, why, summary, want)
			}
		})
	}
}

// liveCard is new_card's args of the live title, with body as its text.
func liveCard(t *testing.T, body string) string {
	return jsonOf(t, map[string]any{"title": liveBrief.Title, "why": liveBrief.Why, "summary": liveBrief.Summary, "body": body,
		"acceptance": []string{"A plan with none closes"}, "track": "direct", "track_reason": "one fix", "size": "small"})
}

// An agent the door refuses in three model responses of one turn files
// its last text on the third, its card_filed row marked unchecked; the
// next turn's filing counts from one again.
func TestTheThirdRefusedNewCardFilesMarkedUnchecked(t *testing.T) {
	r, g := newWritesRig(t)
	instructed(t, r.chat, "sf/code", "sebastian", "new_card")
	r.ledger.chat = &policy.ChatConfig{Confirm: []string{}}
	args := liveCard(t, "Count the refusals.")
	before := r.events.count()
	results, _ := agentRounds(t, r, g, chatPath, []string{"new_card", args}, []string{"new_card", args}, []string{"new_card", args})
	if len(results) != 3 || !strings.HasPrefix(results[0], "Refused: ") || !strings.HasPrefix(results[1], "Refused: ") || results[2] != "Filed sf/code#41 on track direct." {
		t.Fatalf("the three tries read %q", results)
	}
	rows := r.events.all()[before:]
	if len(rows) != 1 || rows[0].Kind != factoryd.EventCardFiled || rows[0].Detail["brief_unchecked"] != true {
		t.Fatalf("rows %+v, want one card_filed row marked unchecked", rows)
	}
	if body, _ := r.fg.issues[0]["body"].(string); !strings.HasPrefix(body, "Why: "+liveBrief.Why+"\n\nSummary: ") {
		t.Fatalf("the issue = %q, want it opening with the why line", body)
	}
	if results, _ = agentCalls(t, r, g, chatPath, "new_card", args); !strings.HasPrefix(results[0], "Refused: ") {
		t.Fatalf("the next turn's first try read %q", results[0])
	}
}

// A refused new_card is kept: the retry sends the corrected fields alone
// and files the card with the kept text, judged whole as a fresh call, at
// the proposal and at the run. A call with a title or a body is whole and
// inherits nothing, and a retry with nothing kept in its thread, none
// refused or the kept one filed, is refused.
func TestARefusedNewCardKeepsTheRest(t *testing.T) {
	const (
		badWhy  = "The board needs it. The human asked."
		kept    = " The card is kept. A call without `title` and `body` retries it with the fields you send laid over it."
		whyNo   = "Refused: The why line gives the reason in one sentence: who needs this, or which problem it removes."
		sumNo   = " The summary says what gets built, what it changes and how it is checked, under 600 characters."
		nothing = "Refused: No refused card is kept in this thread. Send the whole card with its `title`, `why`, `summary`, `body`, `acceptance`, `track` and `track_reason`."
		body    = "Count the hits per route.\n\nShow them on the metrics page, one line per route."
		filed   = "Filed sf/code#41 on track direct."
		why     = `{"why":"The board needs it."}`
	)
	card := func(why, summary string) string {
		return jsonOf(t, map[string]any{"title": "Cache metrics", "why": why, "summary": summary, "body": body, "acceptance": []string{"The hits count"},
			"track": "direct", "track_reason": "one small change", "size": "small"})
	}
	issue := briefHead + body + "\n\nAcceptance:\n- The hits count\n\n```card\nsize: small\n```"
	for _, tc := range []struct {
		name    string
		confirm []string
		rounds  [][]string
		results []string
		// statuses are the new_card calls' stored statuses, oldest first, a
		// Do it's run the last
		statuses []int
		// title and body are the issue filed, none for ""
		title, body string
	}{
		{"a refused why line, then the why line alone, at the proposal", nil,
			[][]string{{"new_card", card(badWhy, "It builds what the title names. A test checks it.")}, {"new_card", why}},
			[]string{whyNo + kept, ""}, []int{400, 0, 0}, "Cache metrics", issue},
		{"a retry in the response of the refused call", []string{},
			[][]string{{"new_card", card(badWhy, "It builds what the title names. A test checks it."), "new_card", why}},
			[]string{whyNo + kept, filed}, []int{400, 0}, "Cache metrics", issue},
		{"a refused why line and summary, then both alone", []string{},
			[][]string{{"new_card", card(badWhy, "")}, {"new_card", `{"why":"The board needs it.","summary":"It builds what the title names. A test checks it."}`}},
			[]string{whyNo + sumNo + kept, filed}, []int{400, 0}, "Cache metrics", issue},
		{"a retry refused again keeps the card", []string{},
			[][]string{{"new_card", card(badWhy, "It builds what the title names. A test checks it.")}, {"new_card", `{"why":"` + badWhy + `"}`}, {"new_card", why}},
			[]string{whyNo + kept, whyNo + kept, filed}, []int{400, 400, 0}, "Cache metrics", issue},
		{"a whole call after a refusal inherits nothing", []string{},
			[][]string{{"new_card", card(badWhy, "It builds what the title names. A test checks it.")},
				{"new_card", `{"title":"Drop the debug lines","why":"The board needs it.","summary":"It builds what the title names. A test checks it.","body":"Remove them from the request log.","acceptance":["The log holds no debug line"],"track":"direct","track_reason":"one small change"}`}},
			[]string{whyNo + kept, filed}, []int{400, 0}, "Drop the debug lines", briefHead + "Remove them from the request log.\n\nAcceptance:\n- The log holds no debug line"},
		{"a retry with nothing kept", []string{},
			[][]string{{"new_card", why}, {"new_card", card(badWhy, "It builds what the title names. A test checks it.")}, {"new_card", why}, {"new_card", why}},
			[]string{nothing, whyNo + kept, filed, nothing}, []int{400, 400, 0, 400}, "Cache metrics", issue},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, g := newWritesRig(t)
			instructed(t, r.chat, "sf/code", "sebastian", "new_card")
			if tc.confirm != nil {
				r.ledger.chat = &policy.ChatConfig{Confirm: tc.confirm}
			}
			before := r.events.count()
			results, tokens := agentRounds(t, r, g, chatPath, tc.rounds...)
			equal(t, "the results", results, tc.results)
			if len(tokens) > 0 {
				doIt(t, r, chatPath, tokens[0])
			}
			rows, err := r.chat.ChatMessages(t.Context(), "sf/code", "sebastian", 0, 100)
			if err != nil {
				t.Fatal(err)
			}
			var statuses []int
			for _, m := range rows {
				for _, c := range m.ToolCalls {
					if c.Name == "new_card" {
						statuses = append(statuses, c.Status)
					}
				}
			}
			equal(t, "the stored statuses", statuses, tc.statuses)
			if len(r.fg.issues) != 1 {
				t.Fatalf("%d issues filed, want one", len(r.fg.issues))
			}
			equal(t, "the issue", []any{r.fg.issues[0]["title"], r.fg.issues[0]["body"]}, []any{tc.title, tc.body})
			for _, e := range r.events.all()[before:] {
				if e.Kind == factoryd.EventCardFiled && e.Detail["brief_unchecked"] != nil {
					t.Errorf("the filing %+v is marked unchecked, want it judged and passed", e)
				}
			}
		})
	}

	t.Run("another thread's kept card", func(t *testing.T) {
		r, g := newWritesRig(t)
		instructed(t, r.chat, "sf/code", "sebastian", "new_card")
		r.ledger.chat = &policy.ChatConfig{Confirm: []string{}}
		results, _ := agentCalls(t, r, g, chatPath, "new_card", card(badWhy, "It builds what the title names. A test checks it."))
		equal(t, "the first thread's result", results, []string{whyNo + kept})
		if _, err := r.chat.NewConversation(t.Context(), "sf/code", "sebastian"); err != nil {
			t.Fatal(err)
		}
		instructed(t, r.chat, "sf/code", "sebastian", "new_card")
		results, _ = agentCalls(t, r, g, chatPath, "new_card", why)
		equal(t, "the new thread's result", results, []string{nothing})
		equal(t, "the issues filed", len(r.fg.issues), 0)
	})
}

// A kept card's retry is laid over the kept card, then judged by every
// filing check, at the proposal and at the run; a retry those checks
// refuse is kept in turn, so the next retry lays its fields over both and
// files the card. An ask's bound new_card is judged as sent: it neither
// retries the kept card nor is kept, and a retry after it still finds the
// kept card.
func TestAKeptCardMeetsTheFilingChecks(t *testing.T) {
	const (
		badWhy  = "The board needs it. The human asked."
		kept    = " The card is kept. A call without `title` and `body` retries it with the fields you send laid over it."
		whyNo   = "Refused: The why line gives the reason in one sentence: who needs this, or which problem it removes."
		summary = "It builds what the title names. A test checks it."
		body    = "Count the hits per route."
		why     = `{"why":"The board needs it."}`
	)
	card := func(why string, acceptance ...string) map[string]any {
		c := map[string]any{"title": "Cache metrics", "why": why, "summary": summary, "body": body, "track": "direct", "track_reason": "one small change", "size": "small"}
		if len(acceptance) > 0 {
			c["acceptance"] = acceptance
		}
		return c
	}
	// stored are the stored calls of new_card and ask, a status and a result each
	stored := func(t *testing.T, r *rig) ([]int, []string) {
		rows, err := r.chat.ChatMessages(t.Context(), "sf/code", "sebastian", 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		var codes []int
		var results []string
		for _, m := range rows {
			for _, c := range m.ToolCalls {
				if c.Name == "new_card" || c.Name == "ask" {
					codes, results = append(codes, c.Status), append(results, c.Result)
				}
			}
		}
		return codes, results
	}
	statuses := func(t *testing.T, r *rig) []int {
		codes, _ := stored(t, r)
		return codes
	}

	for _, at := range []struct {
		name    string
		confirm []string
	}{{"at the proposal", nil}, {"at the run", []string{}}} {
		t.Run("a retry meets the ready check "+at.name, func(t *testing.T) {
			r, g := newWritesRig(t)
			instructed(t, r.chat, "sf/code", "sebastian", "new_card")
			if at.confirm != nil {
				r.ledger.chat = &policy.ChatConfig{Confirm: at.confirm}
			}
			results, tokens := agentRounds(t, r, g, chatPath, []string{"new_card", jsonOf(t, card(badWhy))}, []string{"new_card", why},
				[]string{"new_card", `{"acceptance":["The hits count"]}`})
			last, want := "Filed sf/code#41 on track direct.", []int{http.StatusBadRequest, http.StatusConflict, 0}
			if at.confirm == nil {
				equal(t, "the proposal tokens", len(tokens), 1)
				doIt(t, r, chatPath, tokens[0])
				last, want = "", append(want, 0)
			}
			equal(t, "the results", results, []string{whyNo + kept,
				"Refused: The ready check refuses the filing: card Cache metrics: 0 acceptance tests, want 1 to 10." + kept, last})
			equal(t, "the stored statuses", statuses(t, r), want)
			if len(r.fg.issues) != 1 {
				t.Fatalf("%d issues filed, want one", len(r.fg.issues))
			}
			equal(t, "the issue", []any{r.fg.issues[0]["title"], r.fg.issues[0]["body"]}, []any{"Cache metrics", briefHead + body + "\n\nAcceptance:\n- The hits count\n\n```card\nsize: small\n```"})
		})
	}

	t.Run("a retry meets the queue cap", func(t *testing.T) {
		r, g := newWritesRig(t)
		instructed(t, r.chat, "sf/code", "sebastian", "new_card")
		// t-m, t-a and t-b are queued
		r.ledger.files = map[string]policy.ProjectConfig{"ai-software-factory-code": {Repository: "sf/code", MergeRule: policy.MergeHuman, QueueCap: 3}}
		results, tokens := agentRounds(t, r, g, chatPath, []string{"new_card", jsonOf(t, card(badWhy, "The hits count"))}, []string{"new_card", why})
		equal(t, "the results", results, []string{whyNo + kept,
			"Refused: The ready check refuses the filing: card Cache metrics: the queue holds 3 of its 3 cards; file it when one starts." + kept})
		equal(t, "the proposals", len(tokens), 0)
		r.tasks.mu.Lock()
		for i := range r.tasks.tasks {
			if r.tasks.tasks[i].ID == "t-b" {
				r.tasks.tasks[i].Status = "running"
			}
		}
		r.tasks.mu.Unlock()
		results, tokens = agentRounds(t, r, g, chatPath, []string{"new_card", `{}`})
		equal(t, "the retry once a card starts", results, []string{""})
		doIt(t, r, chatPath, tokens[0])
		equal(t, "the stored statuses", statuses(t, r), []int{http.StatusBadRequest, http.StatusConflict, 0, 0})
		if len(r.fg.issues) != 1 {
			t.Fatalf("%d issues filed, want one", len(r.fg.issues))
		}
		equal(t, "the issue", []any{r.fg.issues[0]["title"], r.fg.issues[0]["body"]}, []any{"Cache metrics", briefHead + body + "\n\nAcceptance:\n- The hits count\n\n```card\nsize: small\n```"})
	})

	t.Run("an ask's bound card", func(t *testing.T) {
		r, g := newWritesRig(t)
		instructed(t, r.chat, "sf/code", "sebastian", "new_card", "escalate")
		ask := func(args string) string {
			return `{"ask":"File the card?","choices":["file it","hold"],"tool":"new_card","args":` + args + `,"choice":"file it"}`
		}
		other := `{"title":"Drop the debug lines","why":"The board needs it.","summary":"` + summary + `","body":"Remove them from the request log.",` +
			`"acceptance":["The log holds no debug line"],"track":"direct","track_reason":"one small change"}`
		results, tokens := agentRounds(t, r, g, chatPath, []string{"new_card", jsonOf(t, card(badWhy, "The hits count"))}, []string{"ask", ask(why)},
			[]string{"new_card", why})
		equal(t, "the results", results, []string{whyNo + kept,
			"Refused: The choice “file it” binds new_card, which refuses it: track: direct builds at once, plan plans first, human is a person's card.", ""})
		equal(t, "the proposal tokens", len(tokens), 1)
		// the proposal ends the turn, so the next ask asks in a turn of its own
		agentRounds(t, r, g, chatPath, []string{"ask", ask(other)})
		codes, results := stored(t, r)
		equal(t, "the stored statuses", codes, []int{http.StatusBadRequest, http.StatusBadRequest, 0, 0})
		equal(t, "the ask's stored result", results[3], "Asked the human. This turn ends. Pressing “file it” runs File a card, title Drop the debug lines, "+
			"why The board needs it., body Remove them from the request log., track direct, track_reason one small change, summary "+summary+
			", acceptance The log holds no debug line. If another press or a message in this thread answers the ask first, nothing runs.")
		r.chat.mu.Lock()
		var stored [][]any
		for _, p := range r.chat.proposals {
			var args map[string]any
			if err := json.Unmarshal(p.Args, &args); err != nil {
				t.Fatal(err)
			}
			stored = append(stored, []any{p.Kind, args["title"], args["body"], args["acceptance"]})
		}
		r.chat.mu.Unlock()
		equal(t, "the stored proposals", stored, [][]any{
			{"proposal", "Cache metrics", body, []any{"The hits count"}},
			{"ask", "Drop the debug lines", "Remove them from the request log.", []any{"The log holds no debug line"}}})
	})
}

// edit, answer's file_card, escalate and routine_write keep a refused call
// as new_card does: the retry sends the field alone and lands the kept
// long text byte for byte; a call with a long
// argument inherits nothing; a kept call of another card, case or tool is
// never used; and a retry with nothing kept is refused with the tool's
// words, or runs as sent where a field left out keeps its value.
func TestEveryToolKeepsItsRefusedCall(t *testing.T) {
	const (
		badWhy  = "The board needs it. The human asked."
		goodWhy = "So the board loads at once."
		whyNo   = "Refused: The why line gives the reason in one sentence: who needs this, or which problem it removes."
		text    = "Entries vanish under load.\n\nThey come back after a restart, one by one."
	)
	t.Run("edit", func(t *testing.T) {
		const kept = " The edit is kept. A call with the same `task_id` and without `title` and `body` retries it with the fields you send laid over it."
		rig := func(t *testing.T) (*rig, *chatGateway) {
			r, g := newWritesRig(t)
			instructed(t, r.chat, "sf/code", "sebastian", "new_card")
			r.ledger.chat = &policy.ChatConfig{Confirm: []string{}}
			r.tasks.mu.Lock()
			for i := range r.tasks.tasks {
				if r.tasks.tasks[i].ID == "t-m" {
					r.tasks.tasks[i].Why, r.tasks.tasks[i].Summary = "So it stops.", "The cache keeps its entries."
				}
			}
			r.tasks.mu.Unlock()
			return r, g
		}
		refusedEdit := jsonOf(t, map[string]any{"task_id": "t-m", "why": badWhy, "body": text})
		r, g := rig(t)
		results, _ := agentRounds(t, r, g, chatPath, []string{"edit", refusedEdit}, []string{"edit", `{"task_id":"#5","why":"` + goodWhy + `"}`})
		equal(t, "the refusal and the retry", results, []string{whyNo + kept, "Edited #5. The card's next session reads the edit."})
		equal(t, "the patch", r.fg.patched, []string{`/api/v1/repos/sf/code/issues/5 {"body":"Why: So the board loads at once.\n\nSummary: ` +
			`The cache keeps its entries.\n\n---\n\nEntries vanish under load.\n\nThey come back after a restart, one by one."}`})

		patched := r.fg.patched
		r, g = rig(t)
		results, _ = agentRounds(t, r, g, chatPath, []string{"edit", refusedEdit},
			[]string{"edit", `{"task_id":"https://console.example/#card=ai-software-factory-code/5:receipt","why":"` + goodWhy + `"}`})
		equal(t, "a retry naming the card by its link", results, []string{whyNo + kept, "Edited #5. The card's next session reads the edit."})
		equal(t, "the link's patch", r.fg.patched, patched)

		r, g = rig(t)
		results, _ = agentRounds(t, r, g, chatPath, []string{"edit", refusedEdit}, []string{"edit", `{"task_id":"t-m","title":"Fix the cache eviction","why":"` + goodWhy + `"}`})
		equal(t, "a whole edit after a refusal", results[1], "Edited #5. The card's next session reads the edit.")
		equal(t, "its patch", r.fg.patched, []string{`/api/v1/repos/sf/code/issues/5 {"body":"Why: So the board loads at once.\n\nSummary: ` +
			`The cache keeps its entries.\n\n---\n\nIt drops entries.","title":"Fix the cache eviction"}`})

		r, g = rig(t)
		results, _ = agentRounds(t, r, g, chatPath, []string{"edit", refusedEdit}, []string{"edit", `{"task_id":"t-a","why":"` + goodWhy + `"}`})
		equal(t, "another card's edit", results[1], "Edited #21. The card's next session reads the edit.")
		for _, p := range r.fg.patched {
			if strings.Contains(p, "Entries vanish") {
				t.Errorf("another card's edit used the kept body: %s", p)
			}
		}

		r, g = rig(t)
		results, _ = agentCalls(t, r, g, chatPath, "edit", `{"task_id":"t-m","why":"`+goodWhy+`"}`)
		equal(t, "an edit with nothing kept runs as sent", results, []string{"Edited #5. The card's next session reads the edit."})
		equal(t, "its patch", r.fg.patched, []string{`/api/v1/repos/sf/code/issues/5 {"body":"Why: So the board loads at once.\n\nSummary: ` +
			`The cache keeps its entries.\n\n---\n\nIt drops entries."}`})
	})

	t.Run("answer's file_card", func(t *testing.T) {
		const (
			kept = " The answer is kept. A call with the same `task_id`, `case_id` and `action` and without `title` and `body` in `args` retries it with the fields you send laid over it."
			none = "Refused: No refused `file_card` answer is kept for this case. Send the whole answer with `args` holding `title`, `why`, `summary` and `body`."
		)
		answer := func(task string, args map[string]any) string {
			return jsonOf(t, map[string]any{"task_id": task, "action": factoryd.ActFileCard, "text": "the cause is elsewhere", "args": args})
		}
		refusedAnswer := answer("t-cap", map[string]any{"title": acceptedBrief.Title, "why": badWhy, "summary": acceptedBrief.Summary, "body": text + "\n\nAcceptance:\n- A plan with none closes"})
		retry := answer("t-cap", map[string]any{"why": acceptedBrief.Why})
		r, g := newWritesRig(t)
		results, tokens := agentRounds(t, r, g, chatPath, []string{"answer", refusedAnswer}, []string{"answer", retry})
		equal(t, "the refusal and the retry", results, []string{whyNo + kept, ""})
		if done := doIt(t, r, chatPath, tokens[0]); len(r.fg.issues) != 1 {
			t.Fatalf("%d issues filed, want one: %q", len(r.fg.issues), done)
		}
		equal(t, "the issue", []any{r.fg.issues[0]["title"], r.fg.issues[0]["body"]}, []any{acceptedBrief.Title, "Why: " + acceptedBrief.Why + "\n\nSummary: " +
			acceptedBrief.Summary + "\n\n---\n\nEntries vanish under load.\n\nThey come back after a restart, one by one.\n\nAcceptance:\n- A plan with none closes\n\nFiled from #14, case 1 (session_cap)."})

		r, g = newWritesRig(t)
		results, tokens = agentRounds(t, r, g, chatPath, []string{"answer", refusedAnswer},
			[]string{"answer", answer("t-cap", map[string]any{"title": "Drop the debug lines", "why": acceptedBrief.Why, "summary": acceptedBrief.Summary,
				"body": "Acceptance:\n- The log holds no debug line"})})
		equal(t, "a whole answer after a refusal", results, []string{whyNo + kept, ""})
		doIt(t, r, chatPath, tokens[0])
		if len(r.fg.issues) != 1 {
			t.Fatalf("%d issues filed, want one", len(r.fg.issues))
		}
		equal(t, "its issue", []any{r.fg.issues[0]["title"], r.fg.issues[0]["body"]}, []any{"Drop the debug lines",
			"Why: " + acceptedBrief.Why + "\n\nSummary: " + acceptedBrief.Summary + "\n\n---\n\nAcceptance:\n- The log holds no debug line\n\nFiled from #14, case 1 (session_cap)."})

		r, g = newWritesRig(t)
		instructed(t, r.chat, "sf/code", "sebastian", "new_card")
		results, _ = agentRounds(t, r, g, chatPath, []string{"answer", refusedAnswer}, []string{"answer", answer("t-a", map[string]any{"why": acceptedBrief.Why})},
			[]string{"new_card", `{"why":"` + acceptedBrief.Why + `"}`})
		equal(t, "another card's and another tool's retry", results, []string{whyNo + kept, none,
			"Refused: No refused card is kept in this thread. Send the whole card with its `title`, `why`, `summary`, `body`, `acceptance`, `track` and `track_reason`."})

		r, g = newWritesRig(t)
		results, _ = agentCalls(t, r, g, chatPath, "answer", retry)
		equal(t, "a retry with nothing kept", results, []string{none})
		equal(t, "the issues filed", len(r.fg.issues), 0)
	})

	t.Run("escalate", func(t *testing.T) {
		const (
			kept = " The ask is kept. A call without `ask` retries it with the fields you send laid over it."
			none = "Refused: No refused ask is kept in this thread. Send the whole ask with its `ask`, `why`, `info`, `recommendation` and `choices`."
		)
		rig := func(t *testing.T) (*rig, *chatGateway, *[]factoryd.HumanQuestion) {
			r, g := newWritesRig(t)
			instructed(t, r.chat, "sf/code", "sebastian", "escalate")
			r.ledger.chat = &policy.ChatConfig{Confirm: []string{}}
			var filed []factoryd.HumanQuestion
			r.c.cfg.Escalate = func(ctx context.Context, _ string, q factoryd.HumanQuestion, _, _ string) (int64, error) {
				if _, refused, _ := factoryd.AdmitBrief(factoryd.BriefText{Title: q.Ask, Why: q.Why}, factoryd.BriefAsk, anyRef{}, factoryd.BriefTry(ctx)); refused != nil {
					return 0, &factoryd.BriefRefusal{Lines: refused}
				}
				filed = append(filed, q)
				return 42, nil
			}
			return r, g, &filed
		}
		const info, rec = "The cache drops entries under load.\n\nA restart brings them back.", "Narrow it: the logs of run 12 show the drops."
		refusedAsk := jsonOf(t, map[string]any{"ask": "Should the cache keep its entries?", "why": badWhy, "info": info, "recommendation": rec, "choices": []string{"Keep them", "Drop them"}})
		r, g, filed := rig(t)
		results, _ := agentRounds(t, r, g, chatPath, []string{"escalate", refusedAsk}, []string{"escalate", `{"why":"` + goodWhy + `"}`})
		if len(results) != 2 || results[0] != whyNo+kept || len(*filed) != 1 {
			t.Fatalf("the refusal and the retry read %q, %d filed", results, len(*filed))
		}
		q := (*filed)[0]
		equal(t, "the ask filed", []any{q.Ask, q.Why, q.Info, q.Recommendation, len(q.Choices)},
			[]any{"Should the cache keep its entries?", goodWhy, "The cache drops entries under load.\n\nA restart brings them back.", rec, 2})

		r, g, filed = rig(t)
		agentRounds(t, r, g, chatPath, []string{"escalate", refusedAsk},
			[]string{"escalate", jsonOf(t, map[string]any{"ask": "Should the cache drop its entries?", "why": goodWhy, "info": "None yet.", "recommendation": rec, "choices": []string{"Yes", "No"}})})
		if len(*filed) != 1 || (*filed)[0].Info != "None yet." {
			t.Fatalf("a whole ask after a refusal filed %+v", *filed)
		}

		r, g, filed = rig(t)
		instructed(t, r.chat, "sf/code", "sebastian", "new_card")
		results, _ = agentRounds(t, r, g, chatPath, []string{"new_card", `{"title":"Cache metrics","why":"` + badWhy + `","summary":"It builds what the title names. A test checks it.","body":"Count hits.","track":"direct","track_reason":"one small change"}`},
			[]string{"escalate", `{"why":"` + goodWhy + `"}`})
		equal(t, "another tool's kept call", results[1], none)

		r, g, filed = rig(t)
		results, _ = agentCalls(t, r, g, chatPath, "escalate", `{"why":"`+goodWhy+`"}`)
		equal(t, "a retry with nothing kept", results, []string{none})
		equal(t, "the asks filed", len(*filed), 0)
	})

	t.Run("routine_write", func(t *testing.T) {
		const kept = " The routine is kept. A call with the same `name` and without `brief_text` retries it with the fields you send laid over it."
		write := func(name, why string) string {
			return jsonOf(t, map[string]any{"name": name, "title": "Dependency update", "why": why, "schedule": []map[string]any{{"cron": "0 6 * * 4"}}, "files": "agent",
				"brief_text": "Update the dependencies.\n\nRun the tests after each one."})
		}
		r, g, infra, _ := routineRig(t)
		results, tokens := agentRounds(t, r, g, "/projects/demo-app/chat", []string{"routine_write", write("dependency-update", badWhy)},
			[]string{"routine_write", `{"name":"dependency-update","why":"So the dependencies stay current."}`})
		equal(t, "the refusal and the retry", results, []string{whyNo + kept, ""})
		doIt(t, r, "/projects/demo-app/chat", tokens[0])
		commit := lastCommit(t, infra)
		equal(t, "the brief written", commit[len(commit)-1], "create factory/routines/demo-app.dependency-update.md\nUpdate the dependencies.\n\nRun the tests after each one.\n")

		r, g, infra, _ = routineRig(t)
		results, tokens = agentRounds(t, r, g, "/projects/demo-app/chat", []string{"routine_write", write("dependency-update", badWhy)},
			[]string{"routine_write", `{"name":"dependency-update","title":"Dependency update","schedule":[{"cron":"0 6 * * 4"}],"files":"agent","brief_text":"Bump one."}`})
		equal(t, "a whole write after a refusal", results, []string{whyNo + kept, ""})
		doIt(t, r, "/projects/demo-app/chat", tokens[0])
		commit = lastCommit(t, infra)
		equal(t, "its brief", commit[len(commit)-1], "create factory/routines/demo-app.dependency-update.md\nBump one.\n")
		if strings.Contains(commit[0], "why:") {
			t.Errorf("a whole write inherited the kept why line: %q", commit[0])
		}

		r, g, infra, _ = routineRig(t)
		results, tokens = agentRounds(t, r, g, "/projects/demo-app/chat", []string{"routine_write", write("dependency-update", badWhy)},
			[]string{"routine_write", `{"name":"weekly-check","title":"Weekly check","schedule":[{"cron":"0 6 * * 1"}],"files":"agent"}`})
		equal(t, "another routine's write", results, []string{whyNo + kept, ""})
		doIt(t, r, "/projects/demo-app/chat", tokens[0])
		if commit := lastCommit(t, infra); len(commit) != 1 || strings.Contains(commit[0], "Update the dependencies") {
			t.Errorf("another routine's write used the kept call: %q", commit)
		}
	})
}

// A restarted plan files its plan anew under the old plan's why line and
// summary, its text opening with the line it continues.
func TestRestartedPlanCarriesTheBrief(t *testing.T) {
	r, _ := newWritesRig(t)
	withLinkshort(r)
	r.tasks.mu.Lock()
	r.tasks.tasks = append(r.tasks.tasks, factoryd.BoardTask{Task: factoryd.Task{ID: "t-br", Kind: "agent", Status: "done", Track: policy.TrackPlan,
		Repository: "linkshort/linkshort", IssueNumber: 30, Objective: "Build the stats\n\nCount the hits.", Why: acceptedBrief.Why, Summary: acceptedBrief.Summary}})
	r.tasks.mu.Unlock()
	r.c.cfg.CheckClosePlan = func(context.Context, string, string, string, bool) error { return nil }
	r.c.cfg.CloseHeldPlan = func(_ context.Context, _, by, note string, _ bool) (int, string, bool, error) {
		return 0, factoryd.PlanCloseWords(by, note, false), false, nil
	}
	_, s := r.loggedIn(t)
	plan, _, _ := r.tasks.Task(t.Context(), "t-br")
	if _, err := r.c.restartPlan(t.Context(), actor{s: s, via: factoryd.ViaButton}, plan, "split it in two"); err != nil {
		t.Fatal(err)
	}
	body, _ := r.fg.issues[0]["body"].(string)
	why, summary, text := factoryd.ParseIssueText(body)
	if r.fg.issues[0]["title"] != "Build the stats" || why != acceptedBrief.Why || summary != acceptedBrief.Summary || !strings.HasPrefix(text, "Continues #30.\n\nCount the hits.") {
		t.Fatalf("the new plan's issue = %v", r.fg.issues[0])
	}
}

// The calls of one model response share a try: three different cards the
// door refuses in one response are each refused, and none files.
func TestOneResponsesFilingsShareATry(t *testing.T) {
	r, g := newWritesRig(t)
	instructed(t, r.chat, "sf/code", "sebastian", "new_card")
	r.ledger.chat = &policy.ChatConfig{Confirm: []string{}}
	results, _ := agentCalls(t, r, g, chatPath, "new_card", liveCard(t, "Count the refusals."), "new_card", liveCard(t, "Count the closes."),
		"new_card", liveCard(t, "Count the waivers."))
	for i, res := range results {
		if !strings.HasPrefix(res, "Refused: ") {
			t.Errorf("card %d read %q, want the refusal", i+1, res)
		}
	}
	if len(results) != 3 || len(r.fg.issues) != 0 {
		t.Fatalf("results %q, issues %v; want three refusals and no issue", results, r.fg.issues)
	}
}

// A human's file_card on the case form files as the New task form does: a
// face that offers it renders its file-as-written box, a brief the door
// refuses comes back with the way to file it as written,
// and with file as written ticked it files, marked unchecked. A title no
// issue can carry is refused for what it is, ticked or not, with no word
// of the box.
func TestCaseFormFilesAsWritten(t *testing.T) {
	r := newRig(t)
	ck, s := r.loggedIn(t)
	r.tasks.set("the findings repeat", factoryd.Task{ID: "t-g", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 21, Objective: "Gate"})
	seatAsk(r, "t-g", factoryd.CaseFindingsRepeated, roomyFacts(nil))
	fileCard, _ := factoryd.AnswerOf(factoryd.ActFileCard)
	r.caseAsks = map[int64]factoryd.CaseAsk{1: {At: time.Now(), Detail: map[string]any{"ask": "Go on?", "story": factoryd.Story{},
		"offers": []factoryd.AskOffer{{Value: factoryd.ActFileCard, Label: fileCard.Label, Effect: fileCard.Effect}}}}}
	if !strings.Contains(escalationOf(t, r, ck, "t-g"), `<input type="checkbox" name="file_card.as_written" value="yes">`) {
		t.Fatalf("the case form offers no file as written:\n%s", escalationOf(t, r, ck, "t-g"))
	}
	form := url.Values{"csrf": {s.csrf}, "project": {"ai-software-factory-code"}, "case_id": {"1"}, "action": {"file_card"},
		"file_card.title": {liveBrief.Title}, "file_card.why": {liveBrief.Why}, "file_card.summary": {liveBrief.Summary}, "file_card.body": {"Count the refusals."}}
	rec := r.do(post("/tasks/t-g/resolve", form), ck)
	refusal := rec.Body.String()
	if rec.Code != http.StatusBadRequest || !strings.Contains(refusal, "tick file as written and press File card again") || len(r.fg.issues) != 0 {
		t.Fatalf("a refused brief = %d %q, issues %v", rec.Code, refusal, r.fg.issues)
	}
	carriesCheck(t, refusal, factoryd.BriefText{Title: liveBrief.Title, Why: liveBrief.Why, Summary: liveBrief.Summary,
		Body: "Count the refusals.\n\nFiled from #21, case 1 (" + string(factoryd.CaseFindingsRepeated) + ")."}, factoryd.BriefHumanIssue)
	for _, ticked := range []string{"", "yes"} {
		long := url.Values{}
		for k, v := range form {
			long[k] = v
		}
		long.Set("file_card.title", strings.Repeat("a", 256))
		long.Set("file_card.as_written", ticked)
		rec := r.do(post("/tasks/t-g/resolve", long), ck)
		if body := rec.Body.String(); rec.Code != http.StatusBadRequest || !strings.Contains(body, "a title of 1 to 255 characters is required") ||
			strings.Contains(body, "file as written") || len(r.fg.issues) != 0 {
			t.Fatalf("a 256-character title, ticked %q = %d %q, issues %v", ticked, rec.Code, body, r.fg.issues)
		}
	}
	form.Set("file_card.as_written", "yes")
	before := r.events.count()
	if rec := r.do(post("/tasks/t-g/resolve", form), ck); rec.Code != http.StatusSeeOther {
		t.Fatalf("file as written = %d %q", rec.Code, rec.Body)
	}
	rows := r.events.all()[before:]
	if len(r.fg.issues) != 1 || !slices.ContainsFunc(rows, func(e factoryd.Event) bool {
		return e.Kind == factoryd.EventCardFiled && e.Detail["brief_unchecked"] == true
	}) {
		t.Fatalf("issues %v, rows %+v; want the card filed marked unchecked", r.fg.issues, rows)
	}
	// the agent's file_card passes the door on its own tries, ticked or not
	args := jsonOf(t, map[string]any{"title": liveBrief.Title, "why": liveBrief.Why, "summary": liveBrief.Summary, "body": "Count the refusals.",
		factoryd.AsWritten: "yes"})
	if code, msg := refused(t, r, "answer", toolInput{TaskID: "t-g", Action: factoryd.ActFileCard, Text: "the cause", Args: json.RawMessage(args)}); code != http.StatusBadRequest ||
		!strings.Contains(msg, "The title has 105 characters.") {
		t.Fatalf("the agent's file_card with as_written = %d %q, want the door's refusal", code, msg)
	}
}

// A human's Do it of the project agent's proposal posts the card under the
// human's own account, yet the card stays the agent's: its card_filed row
// names the chat as the writer and carries the door's mark (the documents
// could not be read at the Do it, so it files unchecked), and the card the
// intake may have made before the row is marked from it.
func TestAConfirmedChatCardStaysTheAgents(t *testing.T) {
	r, g := newWritesRig(t)
	instructed(t, r.chat, "sf/code", "sebastian", "new_card")
	r.ledger.chat = &policy.ChatConfig{DocRepo: "sf/docs"}
	f := withDocs(t, r, map[string]string{"docs/plan.md": "# The plan\n"})
	ck, s := r.loggedIn(t)
	args := `{"title":"Collapse the lanes","why":"The board needs it.","summary":"It builds what the title names. A test checks it.","body":"Builds [the plan](docs/plan.md).","acceptance":["The board shows no lanes"],"track":"direct","track_reason":"the plan is written","size":"small"}`
	g.replies = [][]string{{call(1, "new_card", args)}}
	_, proposed, tokens := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"collapse the lanes"}})
	if len(tokens) != 1 {
		t.Fatalf("new_card proposed %v", proposed)
	}
	f.failTree = true
	before := r.events.count()
	_, done, _ := chatPost(t, r, ck, s, chatPath+"/proposals/"+tokens[0], nil)
	equal(t, "the human's Do it", done, ran("new_card", args, "Filed sf/code#41 on track direct."))
	var filed []factoryd.Event
	for _, e := range r.events.all()[before:] {
		if e.Kind == factoryd.EventCardFiled {
			filed = append(filed, e)
		}
	}
	if len(filed) != 1 || filed[0].Via != factoryd.ViaChat || filed[0].Actor != s.user || filed[0].Detail["brief_unchecked"] != true {
		t.Fatalf("card_filed rows %+v, want one of the chat for %s, marked unchecked", filed, s.user)
	}
	r.fg.mu.Lock()
	calls := slices.Clone(r.fg.calls)
	r.fg.mu.Unlock()
	if !slices.Contains(calls, "POST /api/v1/repos/sf/code/issues Bearer "+s.access) {
		t.Errorf("Forgejo calls %v, want the issue posted with the human's own session", calls)
	}
	equal(t, "the cards marked", r.tasks.marked, []string{"sf/code#41 The board needs it."})
}

// The New task form mirrors each shape of its brief on the issue, and the
// mirror reads back as the form's why line, summary and text: a summary
// without a why line included. The intake stores what it reads
// (factoryd's TestIntakeStoresEveryBriefShape).
func TestNewTaskMirrorsEveryBriefShape(t *testing.T) {
	const text = "The cache drops entries on reload."
	for _, c := range []struct{ why, summary string }{
		{"So the board loads.", "It caches. A test reads it."}, {"So the board loads.", ""}, {"", "It caches. A test reads it."}, {"", ""},
	} {
		r, _ := newRigWithEvents(t)
		ck, s := r.loggedIn(t)
		form := url.Values{"csrf": {s.csrf}, "project": {"ai-software-factory-code"}, "title": {"Keep the cache"}, "why": {c.why},
			"summary": {c.summary}, "body": {text}, "track": {"human"}}
		if rec := r.do(post("/tasks", form), ck); rec.Code != http.StatusSeeOther {
			t.Fatalf("why %q, summary %q: the form = %d: %s", c.why, c.summary, rec.Code, rec.Body)
		}
		if len(r.fg.issues) != 1 {
			t.Fatalf("issues %v, want one", r.fg.issues)
		}
		body, _ := r.fg.issues[0]["body"].(string)
		if why, summary, got := factoryd.ParseIssueText(body); why != c.why || summary != c.summary || got != text {
			t.Errorf("the issue %q reads back as %q, %q, %q; want %q, %q, %q", body, why, summary, got, c.why, c.summary, text)
		}
	}
}

// A human's text stays as written at every door a human files or edits
// through, as at the webhook and the task API: the New task form, the
// case form's file_card and the edit of a human's issue take a text that
// names no card (#999) at the first try, unrefused and unmarked.
func TestAHumansTextPassesEveryHumanDoor(t *testing.T) {
	const text = "Like #999 did."
	r, ev := newRigWithEvents(t)
	ck, s := r.loggedIn(t)
	form := url.Values{"csrf": {s.csrf}, "project": {"ai-software-factory-code"}, "title": {"Keep the cache"}, "body": {text}, "track": {"human"}}
	if rec := r.do(post("/tasks", form), ck); rec.Code != http.StatusSeeOther {
		t.Fatalf("the New task form = %d: %s", rec.Code, rec.Body)
	}
	r.tasks.set("the findings repeat", factoryd.Task{ID: "t-g", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 21, Objective: "Gate"})
	seatAsk(r, "t-g", factoryd.CaseFindingsRepeated, roomyFacts(nil))
	cased := url.Values{"csrf": {s.csrf}, "project": {"ai-software-factory-code"}, "case_id": {"1"}, "action": {"file_card"},
		"file_card.title": {"Keep the cache"}, "file_card.body": {text}}
	if rec := r.do(post("/tasks/t-g/resolve", cased), ck); rec.Code != http.StatusSeeOther {
		t.Fatalf("the case form's file_card = %d: %s", rec.Code, rec.Body)
	}
	for _, e := range ev.all() {
		if e.Kind == factoryd.EventCardFiled && e.Detail["brief_unchecked"] != nil {
			t.Errorf("a human's filing marked unchecked: %+v", e)
		}
	}

	w, _ := newWritesRig(t)
	w.tasks.set("", factoryd.Task{ID: "t-h", Kind: "agent", Status: "queued", Track: policy.TrackDirect, Repository: "sf/code", IssueNumber: 5,
		Source: factoryd.SourceWebhook, Objective: "Fix the cache\n\nIt drops entries."})
	_, ws := w.loggedIn(t)
	if note, err := w.c.doEdit(t.Context(), actor{s: ws, via: factoryd.ViaButton}, "t-h", factoryd.BriefText{Body: text}); err != nil {
		t.Fatalf("the edit of a human's text = %q, %v", note, err)
	}
}

// A chat ask of a human card passes the label model's fact whether its
// title asks for several things: two refuse the first try with the ask's
// rule, one files, and a failed call is a read that failed, not a no.
func TestAChatAsksTitleIsJudgedByTheLabelModel(t *testing.T) {
	r := newRig(t)
	a := actor{s: &session{user: "sebastian"}, repository: "sf/code", via: factoryd.ViaChat, chatTask: "t-chat"}
	b := factoryd.BriefText{Title: "Fund it? Park it?", Why: "The issue names none."}
	for name, tc := range map[string]struct {
		facts   factoryd.TextFacts
		refusal string
	}{
		"two asks":      {textFactsByText{"Fund it? Park it?": true}, "An ask is one question or one instruction."},
		"one ask":       {textFactsByText{}, ""},
		"a failed call": {failingFacts{}, "the label door answered 502"},
	} {
		r.c.cfg.Facts = tc.facts
		_, err := r.c.cardBrief(t.Context(), a, "sf/code", b, factoryd.LabelHuman, 1)
		if got := fmt.Sprint(err); (tc.refusal == "") != (err == nil) || !strings.Contains(got, tc.refusal) {
			t.Errorf("%s: cardBrief = %v, want a refusal holding %q", name, err, tc.refusal)
		}
	}
}
