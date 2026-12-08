package console

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// newWritesRig is the chat rig with the cards the writes need beside #5,
// #11 and #13: #14 t-cap waiting at its session cap (three sessions of
// the policy's three), #7 t-done done, #31 t-f failed, and #21 t-a and
// #22 t-b in the backlog of process spec, which has the dependencies
// block. #21, #22 and #5 t-m are cards of plan t-pl; withPlan adds it.
func newWritesRig(t *testing.T) (*rig, *chatGateway) {
	r, _, g := newChatRig(t)
	r.stopKinds["t-cap"] = factoryd.CaseSessionCap
	r.tasks.mu.Lock()
	defer r.tasks.mu.Unlock()
	for i, bt := range r.tasks.tasks {
		if bt.ID == "t-m" {
			r.tasks.tasks[i].Source, r.tasks.tasks[i].Parent = factoryd.SourcePlan, "t-pl"
		}
	}
	r.tasks.tasks = append(r.tasks.tasks,
		factoryd.BoardTask{Task: factoryd.Task{ID: "t-cap", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 14,
			Objective: "Trim the logs.", Usage: factoryd.TaskUsage{Attempts: 3}},
			Escalation: "the session cap is reached: every finding sent to the agent so far goes to a human\nlast: the checks failed"},
		factoryd.BoardTask{Task: factoryd.Task{ID: "t-done", Kind: "agent", Status: "done", Repository: "sf/code", IssueNumber: 7,
			Objective: "Add the schema."}},
		factoryd.BoardTask{Task: factoryd.Task{ID: "t-f", Kind: "agent", Status: "failed", Repository: "sf/code", IssueNumber: 31,
			Objective: "Add the cache."}},
		factoryd.BoardTask{Task: factoryd.Task{ID: "t-a", Kind: "agent", Status: "queued", Track: policy.TrackDirect, Process: "spec",
			Repository: "sf/code", IssueNumber: 21, Objective: "Add the API.", Source: factoryd.SourcePlan, Parent: "t-pl"}},
		factoryd.BoardTask{Task: factoryd.Task{ID: "t-b", Kind: "agent", Status: "queued", Track: policy.TrackDirect, Process: "spec",
			Repository: "sf/code", IssueNumber: 22, Objective: "Add the web UI.", Source: factoryd.SourcePlan, Parent: "t-pl"}},
		factoryd.BoardTask{Task: factoryd.Task{ID: "t-plan", Kind: "agent", Status: "waiting-human", Track: policy.TrackPlan, Process: "spec",
			Repository: "sf/code", IssueNumber: 40, Objective: "Plan the shortener."}})
	return r, g
}

// withPlan adds plan #30 t-pl, whose cards are also #31 t-k1 and #32
// t-k2, and #33 t-d, a direct card of no plan. They sit apart from the
// rig so the queue holds no more cards than the cards it already counts.
func withPlan(r *rig) {
	r.tasks.mu.Lock()
	defer r.tasks.mu.Unlock()
	r.tasks.tasks = append(r.tasks.tasks,
		factoryd.BoardTask{Task: factoryd.Task{ID: "t-pl", Kind: "agent", Status: "waiting-human", Track: policy.TrackPlan, Process: "spec",
			Repository: "sf/code", IssueNumber: 30, Objective: "Plan the links."}},
		factoryd.BoardTask{Task: factoryd.Task{ID: "t-k1", Kind: "agent", Status: "queued", Track: policy.TrackDirect, Process: "spec",
			Repository: "sf/code", IssueNumber: 31, Objective: "Add the first link.", Source: factoryd.SourcePlan, Parent: "t-pl"}},
		factoryd.BoardTask{Task: factoryd.Task{ID: "t-k2", Kind: "agent", Status: "queued", Track: policy.TrackDirect, Process: "spec",
			Repository: "sf/code", IssueNumber: 32, Objective: "Add the second link.", Source: factoryd.SourcePlan, Parent: "t-pl"}},
		factoryd.BoardTask{Task: factoryd.Task{ID: "t-d", Kind: "agent", Status: "queued", Track: policy.TrackDirect, Process: "spec",
			Repository: "sf/code", IssueNumber: 33, Objective: "Add the lone card."}},
		factoryd.BoardTask{Task: factoryd.Task{ID: "t-d2", Kind: "agent", Status: "queued", Track: policy.TrackDirect, Process: "spec",
			Repository: "sf/code", IssueNumber: 34, Objective: "Add the other lone card."}})
}

// proposeAndDo has the agent call tool with args, which proposes, and the
// member press Do it: it answers the proposal's stream, the Do it's and
// the Do it's undo tokens. A rare tool's call follows the tool_schema call
// that fetches it, whose stream line is not in proposed.
func proposeAndDo(t *testing.T, r *rig, g *chatGateway, tool, args string, corrective ...string) (proposed, done, undo []string) {
	t.Helper()
	ck, s := r.loggedIn(t)
	g.replies = [][]string{{fetchCall(1, tool, args)}}
	for _, c := range corrective {
		g.replies = append(g.replies, []string{say(c)})
	}
	_, proposed, tokens := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"do it"}})
	proposed = slices.DeleteFunc(proposed, func(e string) bool {
		return strings.HasPrefix(e, "tool ") && strings.Contains(e, `,"name":"`+ToolSchemaName+`","result"`)
	})
	if len(tokens) != 1 {
		t.Fatalf("%s proposed %v", tool, proposed)
	}
	_, done, undo = chatPost(t, r, ck, s, chatPath+"/proposals/"+tokens[0], nil)
	return proposed, done, undo
}

// ran is the stream of a Do it of tool with args that answered result
// and offers no undo.
func ran(tool, args, result string) []string {
	return []string{`tool {"arguments":` + args + `,"duration_ms":0,"name":"` + tool + `","result":"` + result + `"}`,
		`applied {"result":"` + result + `","tool":"` + tool + `"}`, `done {}`}
}

// writesOf is what Forgejo was asked to change, "METHOD path" in order.
func writesOf(f *fakeForgejo) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if parts := strings.Fields(c); parts[0] != http.MethodGet {
			out = append(out, parts[0]+" "+parts[1])
		}
	}
	return out
}

// close proposes; Do it comments the note on the card's issue as the
// human, records the close answer and then closes the issue as them, which
// intake turns into the card's end, with one card_closed row via chat. A
// final card refuses with its state. The face's Close button runs the same
// action: one row via button and a 303 to the filtered board.
func TestChatClose(t *testing.T) {
	r, g := newWritesRig(t)
	before := r.events.count()
	args := `{"task_id":"t-m","note":"Superseded by #7."}`
	proposed, done, _ := proposeAndDo(t, r, g, "close", args)
	equal(t, "proposal", proposed, []string{
		`proposal {"arguments":` + args + `,"description":"Close a card, #5 t-m \"Fix the cache. It drops entries.\", note Superseded by #7.","expires":"EXPIRES","id":"TOKEN","tool":"close"}`,
		`done {}`})
	equal(t, "Do it", done, ran("close", args, "Closed #5; factoryd ends the card."))
	equal(t, "Forgejo", writesOf(r.fg), []string{"POST /api/v1/repos/sf/code/issues/5/comments", "PATCH /api/v1/repos/sf/code/issues/5"})
	equal(t, "the close answer", r.closeAnswers, []string{`t-m by sebastian "Superseded by #7." after [POST /api/v1/repos/sf/code/issues/5/comments]`})
	equal(t, "the dropped close answers", r.dropped, []int64(nil))
	equal(t, "the note", r.fg.comments["/api/v1/repos/sf/code/issues/5/comments"], "Superseded by #7.")
	equal(t, "the patch", r.fg.patched, []string{`/api/v1/repos/sf/code/issues/5 {"state":"closed"}`})
	chatRows(t, r.events, before, "sebastian",
		factoryd.Event{Repository: "sf/code", TaskID: "t-m", IssueNumber: 5, Kind: factoryd.EventCardClosed, Detail: map[string]any{"note": "Superseded by #7."}})

	code, msg := refused(t, r, "close", toolInput{TaskID: "t-done"})
	equal(t, "close of a done card", []any{code, msg},
		[]any{http.StatusConflict, "Card #7 is done, so there is nothing to close: a new card continues the work."})

	ck, s := r.loggedIn(t)
	before = r.events.count()
	rec := r.do(post("/tasks/t-m/resolve", url.Values{"action": {factoryd.ActClose}, "csrf": {s.csrf}, "project": {"ai-software-factory-code"}}), ck)
	equal(t, "the button", []any{rec.Code, rec.Header().Get("Location")}, []any{http.StatusSeeOther, "/?project=ai-software-factory-code"})
	checkRows(t, r.events, before, wantRow{kind: factoryd.EventCardClosed, repo: "sf/code", taskID: "t-m", detail: map[string]any{"note": ""}})
	equal(t, "the button's patch", r.fg.patched[1:], []string{`/api/v1/repos/sf/code/issues/5 {"state":"closed"}`})
}

// A merged card's issue closed with its merge, so closing it again sends
// no webhook: the console's and the chat's Close end a merged card through
// CloseCard as the member, its note commented on the issue first, the
// issue left as it is.
func TestClosingAMergedCard(t *testing.T) {
	r, g := newWritesRig(t)
	r.tasks.mu.Lock()
	r.tasks.tasks = append(r.tasks.tasks, factoryd.BoardTask{Task: factoryd.Task{ID: "t-mg", Kind: "agent", Status: "merged", Repository: "sf/code",
		IssueNumber: 9, PRNumber: 19, Objective: "Add the feed."}})
	r.tasks.mu.Unlock()
	before := r.events.count()
	args := `{"task_id":"t-mg","note":"The chain cannot carry it."}`
	_, done, _ := proposeAndDo(t, r, g, "close", args)
	equal(t, "Do it", done, ran("close", args, "Closed #9."))
	equal(t, "closed", r.closed, []string{"t-mg by sebastian"})
	equal(t, "Forgejo", writesOf(r.fg), []string{"POST /api/v1/repos/sf/code/issues/9/comments"})
	equal(t, "the note", r.fg.comments["/api/v1/repos/sf/code/issues/9/comments"], "The chain cannot carry it.")
	chatRows(t, r.events, before, "sebastian",
		factoryd.Event{Repository: "sf/code", TaskID: "t-mg", IssueNumber: 9, Kind: factoryd.EventCardClosed, Detail: map[string]any{"note": "The chain cannot carry it."}})

	ck, s := r.loggedIn(t)
	before = r.events.count()
	rec := r.do(post("/tasks/t-mg/resolve", url.Values{"action": {factoryd.ActClose}, "csrf": {s.csrf}, "project": {"ai-software-factory-code"}}), ck)
	equal(t, "the button", []any{rec.Code, rec.Header().Get("Location")}, []any{http.StatusSeeOther, "/?project=ai-software-factory-code"})
	equal(t, "closed by the button", r.closed, []string{"t-mg by sebastian", "t-mg by sebastian"})
	equal(t, "the patches", r.fg.patched, []string(nil))
	checkRows(t, r.events, before, wantRow{kind: factoryd.EventCardClosed, repo: "sf/code", taskID: "t-mg", detail: map[string]any{"note": ""}})
}

// edit proposes; Do it edits the issue's title as the human, and its
// body to open with the why line and the summary, and the
// card's objective becomes the issue's title and body as Forgejo answers
// them, which the next session's brief reads, with the why line and the
// summary stored on the card; one card_edited row via chat. The proposal
// holds the brief it was offered on (briefSeen). A brief that
// CheckBrief refuses comes back as the tool's refusal, for the agent to
// correct. A running card refuses an edit of its title, and an edit of
// nothing is refused.
func TestChatEdit(t *testing.T) {
	r, g := newWritesRig(t)
	instructed(t, r.chat, "sf/code", "sebastian", "new_card", "escalate")
	before := r.events.count()
	args := `{"task_id":"t-m","title":"Fix the cache eviction","why":"So the board loads at once.","summary":"The cache keeps its entries. A test reads them back."}`
	was, _, _ := r.tasks.Task(t.Context(), "t-m")
	held := `{"task_id":"t-m","title":"Fix the cache eviction","summary":"The cache keeps its entries. A test reads them back.","why":"So the board loads at once.","seen":"` + briefSeen(was) + `"}`
	proposed, done, _ := proposeAndDo(t, r, g, "edit", args)
	equal(t, "proposal", proposed, []string{
		`proposal {"arguments":` + held + `,"description":"Edit a card, #5 t-m \"Fix the cache. It drops entries.\", title Fix the cache eviction, why So the board loads at once., summary The cache keeps its entries. A test reads them back.","expires":"EXPIRES","id":"TOKEN","tool":"edit"}`,
		`done {}`})
	equal(t, "Do it", done, ran("edit", held, "Edited #5. The card's next session reads the edit."))
	equal(t, "the patch", r.fg.patched, []string{`/api/v1/repos/sf/code/issues/5 {"body":"Why: So the board loads at once.\n\nSummary: ` +
		`The cache keeps its entries. A test reads them back.\n\n---\n\nIt drops entries.","title":"Fix the cache eviction"}`})
	k, _, _ := r.tasks.Task(t.Context(), "t-m")
	equal(t, "the brief", []string{k.Objective, k.Why, k.Summary},
		[]string{"Fix the cache eviction\n\nIt drops entries.", "So the board loads at once.", "The cache keeps its entries. A test reads them back."})
	chatRows(t, r.events, before, "sebastian",
		factoryd.Event{Repository: "sf/code", TaskID: "t-m", IssueNumber: 5, Kind: factoryd.EventCardEdited, Detail: map[string]any{
			"title": "Fix the cache eviction", "why": "So the board loads at once.", "summary": "The cache keeps its entries. A test reads them back."}})

	code, msg := refused(t, r, "edit", toolInput{TaskID: "t-m", Title: "Fix the cacheStore eviction"})
	equal(t, "a refused brief", []any{code, msg}, []any{http.StatusBadRequest,
		`The title names "cacheStore". A title uses plain words. Move "cacheStore" to the text.`})
	code, msg = refused(t, r, "edit", toolInput{TaskID: "t-r", Title: "Faster"})
	equal(t, "edit of a running card's title", []any{code, msg}, []any{http.StatusConflict,
		"Card #11 runs a session, which keeps the title and the body it started with. Edit them after the session ends. The why line and the summary can change now."})
	code, msg = refused(t, r, "edit", toolInput{TaskID: "t-m", Body: " \n"})
	equal(t, "edit of nothing", []any{code, msg}, []any{http.StatusBadRequest, "a title, a why line, a summary or a body is required"})
}

// A body alone replaces the issue's text under its why line and summary:
// the objective keeps the title Forgejo answers, and the row counts the
// body's bytes.
func TestEditBody(t *testing.T) {
	r, _ := newWritesRig(t)
	_, s := r.loggedIn(t)
	r.tasks.mu.Lock()
	for i := range r.tasks.tasks {
		if r.tasks.tasks[i].ID == "t-m" {
			r.tasks.tasks[i].Why, r.tasks.tasks[i].Summary = "So the board loads at once.", "The cache keeps its entries."
		}
	}
	r.tasks.mu.Unlock()
	before := r.events.count()
	note, err := r.c.doEdit(t.Context(), actor{s: s, via: factoryd.ViaButton}, "t-m", factoryd.BriefText{Body: "Entries vanish under load."})
	equal(t, "doEdit", []any{note, err}, []any{"Edited #5. The card's next session reads the edit.", nil})
	equal(t, "the patch", r.fg.patched, []string{`/api/v1/repos/sf/code/issues/5 {"body":"Why: So the board loads at once.\n\n` +
		`Summary: The cache keeps its entries.\n\n---\n\nEntries vanish under load."}`})
	k, _, _ := r.tasks.Task(t.Context(), "t-m")
	equal(t, "the objective", k.Objective, "Fix the cache\n\nEntries vanish under load.")
	checkRows(t, r.events, before, wantRow{kind: factoryd.EventCardEdited, repo: "sf/code", taskID: "t-m", detail: map[string]any{"body_bytes": 26}})
}

// A running card takes a why line and a summary, which its next session
// reads, with its title as it stands, as the drawer's form posts it, and
// its issue opens with them over the text as it stands; a new title or
// body waits for the session's end.
func TestEditOfARunningCard(t *testing.T) {
	r, _ := newWritesRig(t)
	_, s := r.loggedIn(t)
	k, _, _ := r.tasks.Task(t.Context(), "t-r")
	a := actor{s: s, via: factoryd.ViaButton}
	note, err := r.c.doEdit(t.Context(), a, "t-r", factoryd.BriefText{Title: factoryd.CardTitle(k), Why: "So the board loads at once.",
		Summary: "The board reads one query. A test times it."})
	equal(t, "the why line and summary", []any{note, err}, []any{"Edited #11. The card's next session reads the edit.", nil})
	k, _, _ = r.tasks.Task(t.Context(), "t-r")
	equal(t, "stored", []string{k.Why, k.Summary}, []string{"So the board loads at once.", "The board reads one query. A test times it."})
	equal(t, "the patches", r.fg.patched, []string{`/api/v1/repos/sf/code/issues/11 {"body":"Why: So the board loads at once.\n\n` +
		`Summary: The board reads one query. A test times it.\n\n---\n\nIt drops entries."}`})
	for _, edit := range []factoryd.BriefText{{Title: "Speed up the board at once"}, {Body: "It reads one query."}} {
		_, err := r.c.doEdit(t.Context(), a, "t-r", edit)
		var no *refusal
		if !errors.As(err, &no) || no.status != http.StatusConflict || !strings.HasPrefix(no.msg, "Card #11 runs a session, which keeps the title and the body") {
			t.Errorf("edit %+v of a running card = %v, want 409", edit, err)
		}
	}
}

// A card filed before the rules keeps its 111-character title and takes
// a why line and a summary, queued and running: an edit is checked on the
// fields it changes. Its unchecked mark stays, as its whole brief still
// fails.
func TestEditOfABriefFiledBeforeTheRules(t *testing.T) {
	r, _ := newWritesRig(t)
	_, s := r.loggedIn(t)
	const old = "The two reproducible manifests name the proofs trees: the red goes green and the merge records the six verdicts"
	r.tasks.mu.Lock()
	for i := range r.tasks.tasks {
		if k := &r.tasks.tasks[i]; k.ID == "t-m" || k.ID == "t-r" {
			k.Objective, k.BriefUnchecked = old+"\n\nThe body.", true
		}
	}
	r.tasks.mu.Unlock()
	for _, id := range []string{"t-m", "t-r"} {
		_, err := r.c.doEdit(t.Context(), actor{s: s, via: factoryd.ViaButton}, id, factoryd.BriefText{Title: old,
			Why: "So the proofs run on the merge.", Summary: "Two manifests name the proofs trees. A test builds both."})
		k, _, _ := r.tasks.Task(t.Context(), id)
		if err != nil || k.Why != "So the proofs run on the merge." || k.Summary != "Two manifests name the proofs trees. A test builds both." || !k.BriefUnchecked {
			t.Errorf("%s (%s): doEdit = %v, stored %q, %q, unchecked %v", id, k.Status, err, k.Why, k.Summary, k.BriefUnchecked)
		}
	}
	head := `{"body":"Why: So the proofs run on the merge.\n\nSummary: Two manifests name the proofs trees. A test builds both.\n\n---\n\nIt drops entries."}`
	equal(t, "the patches", r.fg.patched, []string{"/api/v1/repos/sf/code/issues/5 " + head, "/api/v1/repos/sf/code/issues/11 " + head})
}

// The probe for the unchecked mark reads the whole brief on its own: a
// link in the stored summary that cannot be checked keeps the mark and
// never fails the edit of the why line.
func TestEditKeepsTheMarkWhenItsProbeCannotRead(t *testing.T) {
	r, _ := newWritesRig(t)
	r.ledger.chat = &policy.ChatConfig{DocRepo: "sf/docs", Confirm: []string{}}
	_, s := r.loggedIn(t)
	r.tasks.mu.Lock()
	for i := range r.tasks.tasks {
		if k := &r.tasks.tasks[i]; k.ID == "t-m" {
			k.Summary, k.BriefUnchecked = "This part of [Phase B](docs/plan.md#phase-b) waits.", true
		}
	}
	r.tasks.mu.Unlock()
	note, err := r.c.doEdit(t.Context(), actor{s: s, via: factoryd.ViaButton}, "t-m", factoryd.BriefText{Why: "So the board loads at once."})
	equal(t, "doEdit", []any{note, err}, []any{"Edited #5. The card's next session reads the edit.", nil})
	k, _, _ := r.tasks.Task(t.Context(), "t-m")
	equal(t, "stored", []any{k.Why, k.BriefUnchecked}, []any{"So the board loads at once.", true})
}

// A card whose repository is no owner/name has no issue to resolve #N
// against: the edit says so, and no retry is offered.
func TestEditOfACardInAMalformedRepository(t *testing.T) {
	r, _ := newWritesRig(t)
	_, s := r.loggedIn(t)
	r.tasks.mu.Lock()
	for i := range r.tasks.tasks {
		if k := &r.tasks.tasks[i]; k.ID == "t-m" {
			k.Repository = "code"
		}
	}
	r.tasks.mu.Unlock()
	_, err := r.c.doEdit(t.Context(), actor{s: s, via: factoryd.ViaButton}, "t-m", factoryd.BriefText{Why: "So the board loads as #999 asked."})
	var no *refusal
	if !errors.As(err, &no) || no.msg != `The brief's references cannot be checked: the card's repository "code" is no owner/name.` {
		t.Fatalf("doEdit in a malformed repository = %v", err)
	}
}

// The edit door resolves the brief's references: #11 is a card of the
// project and a link names a document heading as the document renderer
// ids it, and a link to code or inside the text is no document. A heading
// the document lacks and an issue Forgejo does not know come back as
// refusals. A console without the docs token answers 503 and names who
// sets it, a document repository that cannot be read answers 502, and
// nothing is stored.
func TestEditResolvesTheBriefsReferences(t *testing.T) {
	r, _ := newWritesRig(t)
	r.ledger.chat = &policy.ChatConfig{DocRepo: "sf/docs", Confirm: []string{}}
	withDocs(t, r, map[string]string{"docs/plan.md": "# The plan\n\n## Phase B\n\nThe reader first.\n"})
	_, s := r.loggedIn(t)
	edit := func(summary string) (string, error) {
		return r.c.doEdit(t.Context(), actor{s: s, via: factoryd.ViaButton}, "t-m",
			factoryd.BriefText{Why: "So the board loads at once.", Summary: summary})
	}
	if note, err := edit("It changes [the board](internal/console/board.go), see [the goals](#2-goals)."); err != nil {
		t.Fatalf("a link to code and one inside the text = %q, %v", note, err)
	}
	const passes = "This part of [Phase B](docs/plan.md#phase-b) waits for #11."
	if note, err := edit(passes); err != nil {
		t.Fatalf("a brief whose references resolve = %q, %v", note, err)
	}
	for _, c := range []struct{ summary, want string }{
		{"It follows [the goals](docs/plan.md#goals).", "The document docs/plan.md has no heading goals."},
		{"It follows [the goals](docs/goals.md).", "There is no document docs/goals.md."},
		{"Like #999 did.", "#999 is no card or pull request of this project."},
	} {
		_, err := edit(c.summary)
		var no *refusal
		if !errors.As(err, &no) || no.status != http.StatusBadRequest || no.msg != c.want {
			t.Errorf("summary %q = %v, want 400 %q", c.summary, err, c.want)
		}
	}
	const again = "This part of [Phase B](docs/plan.md#phase-b) still waits for #11."
	token := r.c.cfg.DocsToken
	r.c.cfg.DocsToken = ""
	_, err := edit(again)
	var no *refusal
	if !errors.As(err, &no) || no.status != http.StatusServiceUnavailable || no.msg != "The brief's links cannot be checked: the console has no access "+
		"to the project's document repository, as no docs token is set (FORGEJO_DOCS_TOKEN). A human who runs the factory must set it." {
		t.Errorf("a console with no docs token = %v, want 503 naming the token and who sets it", err)
	}
	r.c.cfg.DocsToken = token
	r.c.cfg.ForgejoURL = "http://127.0.0.1:1"
	_, err = edit(again)
	if !errors.As(err, &no) || no.status != http.StatusBadGateway || !strings.HasPrefix(no.msg, "The brief's references could not be checked: the documents could not be read") {
		t.Errorf("an unreadable document repository = %v, want 502 naming the documents", err)
	}
	if k, _, _ := r.tasks.Task(t.Context(), "t-m"); k.Summary != passes {
		t.Fatalf("a refused brief stored the summary %q", k.Summary)
	}
}

// give_room proposes on the card at its session cap, naming the room and
// holding its guard; Do it gives its live case the room through Act on the
// human's rung, with the guard Act weighs, the human's answer the note
// posted on its issue, and Act's grant row names the comment.
func TestChatGiveRoom(t *testing.T) {
	r, g := newWritesRig(t)
	r.openCases = map[string][]factoryd.Case{"t-cap": {{ID: 1, TaskID: "t-cap", Kind: factoryd.CaseSessionCap, Status: factoryd.CaseAtHuman}}}
	// at the cap, with no start left, the room now is 0 and 2 more aim at 2
	// on the ahead-of-time row: 2 starts, 2 x 14 - 18 = 10 minutes (600 s)
	// and 2 x 1.20 - 2.10 = 0.30 EUR, a budget of 6.30 under the 7.00 limit
	f := aheadRow()
	f.Kind, f.SessionCap = factoryd.CaseSessionCap, 3
	r.roomFacts = map[string]factoryd.CaseFacts{"t-cap": f}
	before := r.events.count()
	args := `{"task_id":"t-cap","sessions":2,"money":true,"text":"Trim to 1 MB first."}`
	stored := `{"task_id":"t-cap","text":"Trim to 1 MB first.","sessions":2,"money":true,` +
		`"shown":{"shown_agent_time_s":"600","shown_eur":"0.30","shown_limit":"0.00","shown_now":"0","shown_starts":"2"}}`
	proposed, done, _ := proposeAndDo(t, r, g, "give_room", args)
	equal(t, "proposal", proposed, []string{
		`proposal {"arguments":` + stored + `,"description":"Give a card more room, #14 t-cap \"Trim the logs.\", 2 sessions' worth (10 min, 0.30 EUR and 2 more sessions to start), text Trim to 1 MB first.","expires":"EXPIRES","id":"TOKEN","tool":"give_room"}`,
		`done {}`})
	equal(t, "Do it", done, ran("give_room", stored, "Case 1 took extend."))
	got, posts := actedOnce(t, r)
	equal(t, "the room", []any{got, posts}, []any{factoryd.ActInput{TaskID: "t-cap", CaseID: 1, By: "sebastian", Via: factoryd.ViaChat, Rung: 3,
		Res: factoryd.Resolution{Action: factoryd.ActExtend, Args: map[string]any{"sessions": 2, "money": true, "shown_now": "0", "shown_starts": "2",
			"shown_agent_time_s": "600", "shown_eur": "0.30", "shown_limit": "0.00"}, Note: "Trim to 1 MB first."}}, true})
	equal(t, "the comment", r.fg.comments["/api/v1/repos/sf/code/issues/14/comments"], "Trim to 1 MB first.")
	chatRows(t, r.events, before, "sebastian",
		factoryd.Event{Repository: "sf/code", TaskID: "t-cap", IssueNumber: 14, Kind: factoryd.EventSessionGranted,
			Detail: map[string]any{"action": factoryd.ActExtend, "case_id": int64(1), "answer": "Trim to 1 MB first.", "comment": int64(1)}})
}

// Roadmap 237: give_room, answer and a comment on a card waiting for
// an answer carry at most factoryd.MaxAnswer bytes, as the answer box
// does, and post nothing longer. A comment on a card in the backlog, or
// on a plan waiting on its approvers (the planner gets it whole), keeps
// the 64 KiB bound.
func TestChatAnswerTextsBoundedAtMaxAnswer(t *testing.T) {
	r, _ := newWritesRig(t)
	long := strings.Repeat("x", 4001)
	for _, tc := range []struct{ tool, id string }{{"give_room", "t-cap"}, {"answer", "t-e"}, {"comment", "t-e"}} {
		code, msg := refused(t, r, tc.tool, toolInput{TaskID: tc.id, Text: long})
		equal(t, tc.tool+" on "+tc.id, []any{code, msg}, []any{http.StatusBadRequest, "An answer of 1 to 4000 bytes is required, and this one has 4001."})
	}
	equal(t, "the comments", len(r.fg.comments), 0)
	_, s := r.loggedIn(t)
	a := actor{s: s, repository: "sf/code", via: factoryd.ViaChat}
	for _, id := range []string{"t-m", "t-plan"} {
		if _, _, err := r.c.doComment(t.Context(), a, id, long); err != nil {
			t.Errorf("comment on %s: %v", id, err)
		}
	}
	equal(t, "the comments", len(r.fg.comments), 2)
}

// set_dependency proposes; Do it stores the edge and makes the issue
// depend on the other's as the bot, with one dependency_set row via chat,
// and offers its inverse as the undo. A card that started refuses, a
// process without the dependencies block refuses, a cycle refuses naming
// the dependency or the hold that closes it; remove takes the edge off
// both, and its undo puts it back.
func TestChatSetDependency(t *testing.T) {
	r, g := newWritesRig(t)
	withPlan(r)
	ck, s := r.loggedIn(t)
	before := r.events.count()
	args := `{"task_id":"t-b","depends_on":"t-a"}`
	proposed, done, _ := proposeAndDo(t, r, g, "set_dependency", args)
	equal(t, "proposal", proposed, []string{
		`proposal {"arguments":` + args + `,"description":"Set a dependency, #22 t-b \"Add the web UI.\", depends on #21 t-a \"Add the API.\"","expires":"EXPIRES","id":"TOKEN","tool":"set_dependency"}`,
		`done {}`})
	set := "#22 depends on #21 now."
	equal(t, "Do it", done, []string{`tool {"arguments":` + args + `,"duration_ms":0,"name":"set_dependency","result":"` + set + `"}`,
		`applied {"result":"` + set + `","tool":"set_dependency","undo":"TOKEN"}`, `done {}`})
	equal(t, "the stored edges", r.tasks.deps, map[string][]string{"t-b": {"t-a"}})
	equal(t, "the issue dependencies", r.issueDeps, []string{"sf/code#22 on #21"})
	row := func(removed bool) factoryd.Event {
		return factoryd.Event{Repository: "sf/code", TaskID: "t-b", IssueNumber: 22, Kind: factoryd.EventDependencySet,
			Detail: map[string]any{"depends_on": "t-a", "removed": removed}}
	}
	chatRows(t, r.events, before, "sebastian", row(false))

	r.tasks.setHold("t-k1", &factoryd.CardHold{Reason: "after #32", Release: "t-k2", By: "sebastian"})
	for _, tc := range []struct {
		in   toolInput
		code int
		want string
	}{
		{toolInput{TaskID: "t-k2", DependsOn: "t-k1"}, http.StatusConflict, "#31 already waits on #32, through its dependencies or a hold, so #32 cannot depend on #31."},
		{toolInput{TaskID: "t-r", DependsOn: "t-a"}, http.StatusConflict,
			"Card #11 runs an agent session, not a card that has not started: send it a message, which reaches its session, and its pull request comes when the session ends."},
		{toolInput{TaskID: "t-m", DependsOn: "t-a"}, http.StatusConflict, "Process maintenance has no dependencies block: its cards do not wait on others."},
		{toolInput{TaskID: "t-a", DependsOn: "t-b"}, http.StatusConflict, "#22 already waits on #21, through its dependencies or a hold, so #21 cannot depend on #22."},
		{toolInput{TaskID: "t-b", DependsOn: "t-a"}, http.StatusConflict, "#22 already depends on #21."},
		{toolInput{TaskID: "t-a", DependsOn: "t-done"}, http.StatusConflict,
			"Card #7 is done, not a card that is not final: a new card continues the work."},
		{toolInput{TaskID: "t-a", DependsOn: "t-m", Remove: true}, http.StatusConflict, "#21 does not depend on #5."},
		{toolInput{TaskID: "t-a", DependsOn: "t-a"}, http.StatusBadRequest, "a card cannot depend on itself"},
		{toolInput{TaskID: "t-k1", DependsOn: "t-d"}, http.StatusConflict,
			"#31 is in plan #30 and #33 is in no plan. A dependency joins cards of one plan only: to keep #31 from starting until #33 is merged or done, `hold_card` holds #31 with #33 as its release card."},
		{toolInput{TaskID: "t-d", DependsOn: "t-k1"}, http.StatusConflict,
			"#33 is in no plan and #31 is in plan #30. A dependency joins cards of one plan only: to keep #33 from starting until #31 is merged or done, `hold_card` holds #33 with #31 as its release card."},
		{toolInput{TaskID: "t-d2", DependsOn: "t-d"}, http.StatusConflict,
			"#34 is in no plan and #33 is in no plan. A dependency joins cards of one plan only: to keep #34 from starting until #33 is merged or done, `hold_card` holds #34 with #33 as its release card."},
	} {
		code, msg := refused(t, r, "set_dependency", tc.in)
		equal(t, "set_dependency "+tc.in.TaskID+" on "+tc.in.DependsOn, []any{code, msg}, []any{tc.code, tc.want})
	}

	args = `{"task_id":"t-b","depends_on":"t-a","remove":true}`
	proposed, done, undo := proposeAndDo(t, r, g, "set_dependency", args)
	equal(t, "removal's proposal", proposed, []string{
		`proposal {"arguments":` + args + `,"description":"Set a dependency, #22 t-b \"Add the web UI.\", no longer depends on #21 t-a \"Add the API.\"","expires":"EXPIRES","id":"TOKEN","tool":"set_dependency"}`,
		`done {}`})
	gone := "#22 no longer depends on #21."
	equal(t, "removal's Do it", done, []string{`tool {"arguments":` + args + `,"duration_ms":0,"name":"set_dependency","result":"` + gone + `"}`,
		`applied {"result":"` + gone + `","tool":"set_dependency","undo":"TOKEN"}`, `done {}`})
	equal(t, "the stored edges", r.tasks.deps, map[string][]string{"t-b": {}})
	equal(t, "the issue dependencies", r.issueDeps, []string{})
	chatRows(t, r.events, before, "sebastian", row(false), row(true))

	_, events, _ := chatPost(t, r, ck, s, chatPath+"/undo/"+undo[0], nil)
	equal(t, "the removal's undo", events, []string{`tool {"arguments":{},"duration_ms":0,"name":"undo set_dependency","result":"` + set + `"}`,
		`applied {"result":"` + set + `","tool":"set_dependency"}`, `done {}`})
	equal(t, "the stored edges", r.tasks.deps, map[string][]string{"t-b": {"t-a"}})
	equal(t, "the issue dependencies", r.issueDeps, []string{"sf/code#22 on #21"})
	chatRows(t, r.events, before, "sebastian", row(false), row(true), row(false))
}

// set_dependency between two cards of one plan succeeds, and an edge
// across groups already in the store can still be removed.
func TestChatSetDependencyInsideAPlan(t *testing.T) {
	r, g := newWritesRig(t)
	withPlan(r)
	args := `{"task_id":"t-k2","depends_on":"t-k1"}`
	_, done, _ := proposeAndDo(t, r, g, "set_dependency", args)
	set := "#32 depends on #31 now."
	equal(t, "Do it", done, []string{`tool {"arguments":` + args + `,"duration_ms":0,"name":"set_dependency","result":"` + set + `"}`,
		`applied {"result":"` + set + `","tool":"set_dependency","undo":"TOKEN"}`, `done {}`})

	r.tasks.deps = map[string][]string{"t-k1": {"t-d"}}
	args = `{"task_id":"t-k1","depends_on":"t-d","remove":true}`
	_, done, _ = proposeAndDo(t, r, g, "set_dependency", args)
	gone := "#31 no longer depends on #33."
	equal(t, "removal", done, []string{`tool {"arguments":` + args + `,"duration_ms":0,"name":"set_dependency","result":"` + gone + `"}`,
		`applied {"result":"` + gone + `","tool":"set_dependency","undo":"TOKEN"}`, `done {}`})
}

// set_dependency between a plan's card and the successor that carries
// another key of that plan joins two cards of one plan.
func TestChatSetDependencyOnAPlanCardsSuccessor(t *testing.T) {
	r, g := newWritesRig(t)
	withPlan(r)
	r.tasks.mu.Lock()
	r.tasks.tasks = append(r.tasks.tasks, factoryd.BoardTask{Task: factoryd.Task{ID: "t-ks", Kind: "agent", Status: "queued", Track: policy.TrackDirect,
		Process: "spec", Repository: "sf/code", IssueNumber: 35, Objective: "Add the first link, carried on.", Source: factoryd.SourceSuccessor,
		Parent: "t-pl", PlanKey: "first"}})
	r.tasks.mu.Unlock()
	args := `{"task_id":"t-k2","depends_on":"t-ks"}`
	_, done, _ := proposeAndDo(t, r, g, "set_dependency", args)
	set := "#32 depends on #35 now."
	equal(t, "Do it", done, []string{`tool {"arguments":` + args + `,"duration_ms":0,"name":"set_dependency","result":"` + set + `"}`,
		`applied {"result":"` + set + `","tool":"set_dependency","undo":"TOKEN"}`, `done {}`})
}

// new_card takes a track with its one-line reason, and a size: the
// proposal names them, and Do it files the issue with its track's label
// and its body ending in the size line; the card_filed row records the
// track and the reason.
func TestChatNewCardSize(t *testing.T) {
	r, g := newWritesRig(t)
	instructed(t, r.chat, "sf/code", "sebastian", "new_card", "escalate")
	before := r.events.count()
	args := `{"title":"Cache metrics","why":"The board needs it.","summary":"It builds what the title names. A test checks it.","body":"Count hits.","acceptance":["The hits count"],"track":"direct","track_reason":"one small change","size":"large"}`
	proposed, done, _ := proposeAndDo(t, r, g, "new_card", args)
	equal(t, "proposal", proposed, []string{
		`proposal {"arguments":` + args + `,"description":"File a card, title Cache metrics, why The board needs it., body Count hits., track direct, track_reason one small change, size large, summary It builds what the title names. A test checks it., acceptance The hits count","expires":"EXPIRES","id":"TOKEN","tool":"new_card"}`,
		`done {}`})
	equal(t, "Do it", done, ran("new_card", args, "Filed sf/code#41 on track direct."))
	equal(t, "the issue's body", r.fg.issues[0]["body"], briefHead+"Count hits.\n\nAcceptance:\n- The hits count\n\n```card\nsize: large\n```")
	equal(t, "the issue's labels", fmt.Sprint(r.fg.issues[0]["labels"]), "[1]")
	chatRows(t, r.events, before, "sebastian", factoryd.Event{Repository: "sf/code", IssueNumber: 41, Kind: factoryd.EventCardFiled,
		Detail: map[string]any{"track": "direct", "reason": "one small change", "title": "Cache metrics", "size": "large", "thread": int64(1)}})
}

// A new_card call without a size files: the sizing step sizes the card
// before its first session.
func TestChatNewCardFilesWithoutASize(t *testing.T) {
	r, g := newWritesRig(t)
	instructed(t, r.chat, "sf/code", "sebastian", "new_card", "escalate")
	before := r.events.count()
	args := `{"title":"Cache metrics","why":"The board needs it.","summary":"It builds what the title names. A test checks it.","body":"Count hits.","acceptance":["The hits count"],"track":"direct","track_reason":"one small change"}`
	_, done, _ := proposeAndDo(t, r, g, "new_card", args)
	equal(t, "Do it", done, ran("new_card", args, "Filed sf/code#41 on track direct."))
	equal(t, "the issue's body", r.fg.issues[0]["body"], briefHead+"Count hits.\n\nAcceptance:\n- The hits count")
	chatRows(t, r.events, before, "sebastian", factoryd.Event{Repository: "sf/code", IssueNumber: 41, Kind: factoryd.EventCardFiled,
		Detail: map[string]any{"track": "direct", "reason": "one small change", "title": "Cache metrics", "thread": int64(1)}})
}

// new_card files nothing without a track or the one line why: the
// proposal refuses a call that names no track, one of the old lanes, or
// a blank track_reason, so the agent corrects it before Do it, and the
// run refuses them too; plan on a process without a plan track is the
// project's refusal.
func TestChatNewCardNeedsATrackAndItsReason(t *testing.T) {
	r, g := newWritesRig(t)
	instructed(t, r.chat, "sf/code", "sebastian", "new_card", "escalate")
	// the run refuses, and the chat's call keeps the card (keptRefusal)
	runNoTrack, runNoReason := "track: direct builds at once, plan plans first, human is a person's card.", "`track_reason`: why the card takes track direct, one line."
	noTrack, noReason := runNoTrack+cardKept, runNoReason+cardKept
	ck, s := r.loggedIn(t)
	for args, refusal := range map[string]string{
		`{"title":"Cache metrics"}`: noTrack,
		`{"title":"Cache metrics","why":"The board needs it.","summary":"It builds what the title names. A test checks it.","track":"backlog","track_reason":"later"}`: noTrack,
		`{"title":"Cache metrics","why":"The board needs it.","summary":"It builds what the title names. A test checks it.","track":"ready","track_reason":"now"}`:     noTrack,
		`{"title":"Cache metrics","why":"The board needs it.","summary":"It builds what the title names. A test checks it.","track":"direct"}`:                         noReason,
		`{"title":"Cache metrics","why":"The board needs it.","summary":"It builds what the title names. A test checks it.","track":"direct","track_reason":"  "}`:     noReason,
	} {
		g.replies = [][]string{{call(1, "new_card", args)}, {say("Refused.")}}
		_, events, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"file it"}})
		equal(t, "the proposal of "+args, events, []string{
			`tool {"arguments":` + args + `,"duration_ms":0,"name":"new_card","result":"Refused: ` + refusal + `"}`, `text {"text":"Refused."}`, `done {}`})
	}
	for _, tc := range []struct {
		in      toolInput
		refusal string
	}{
		{toolInput{Title: "Cache metrics"}, runNoTrack},
		{toolInput{Title: "Cache metrics", Why: "The board needs it.", Summary: "It builds what the title names. A test checks it.", Track: "direct", TrackReason: " \t "}, runNoReason},
		{toolInput{Title: "Cache metrics", Why: "The board needs it.", Summary: "It builds what the title names. A test checks it.", Track: "plan", TrackReason: "a spec"},
			"Project ai-software-factory-code follows process maintenance, which has no plan track: file the card on track direct."},
	} {
		code, msg := refused(t, r, "new_card", tc.in)
		equal(t, "the run of "+tc.in.Track, []any{code, msg}, []any{http.StatusBadRequest, tc.refusal})
	}
	equal(t, "the issues filed", len(r.fg.issues), 0)
}

// new_card carries a pull request: carry_pr files the issue with its body
// ending in the Carries line that puts the head in the agent's clone. A
// brief that asks the sandbox to obtain a pull request's commits without
// carry_pr is refused at the proposal, so the agent corrects it before
// Do it, and the run refuses it too.
func TestChatNewCardCarriesAPullRequest(t *testing.T) {
	r, g := newWritesRig(t)
	instructed(t, r.chat, "sf/code", "sebastian", "new_card", "escalate")
	r.fg.setPull("/api/v1/repos/sf/code/pulls/9", "open", false)
	before := r.events.count()
	args := `{"title":"Re-land the feed fix","why":"The board needs it.","summary":"It builds what the title names. A test checks it.","body":"Carry pull request #9 to green checks.","acceptance":["The checks are green"],"track":"direct","track_reason":"the fix is known","size":"small","carry_pr":9}`
	proposed, done, _ := proposeAndDo(t, r, g, "new_card", args)
	equal(t, "proposal", proposed, []string{
		`proposal {"arguments":` + args + `,"description":"File a card, title Re-land the feed fix, why The board needs it., body Carry pull request #9 to green checks., track direct, track_reason the fix is known, size small, summary It builds what the title names. A test checks it., carries #9, acceptance The checks are green","expires":"EXPIRES","id":"TOKEN","tool":"new_card"}`,
		`done {}`})
	equal(t, "Do it", done, ran("new_card", args, "Filed sf/code#41 on track direct."))
	equal(t, "the issue's body", r.fg.issues[0]["body"], briefHead+"Carry pull request #9 to green checks.\n\nAcceptance:\n- The checks are green\n\n```card\nsize: small\ncarry_pr: 9\n```")
	chatRows(t, r.events, before, "sebastian", factoryd.Event{Repository: "sf/code", IssueNumber: 41, Kind: factoryd.EventCardFiled,
		Detail: map[string]any{"track": "direct", "reason": "the fix is known", "title": "Re-land the feed fix", "size": "small", "carry": int64(9), "thread": int64(1)}})

	for _, brief := range []string{
		"Carry pull request #9 to green checks.",
		"Get PR #1257's original diff and reapply it.",
		"Cherry-pick the commits of pull request #9.",
		"Rebase the PR onto main.",
		"Fetch refs/pull/1257/head.",
	} {
		if !carryAsk.MatchString(brief) {
			t.Errorf("%q asks the sandbox to obtain a pull request's commits", brief)
		}
	}
	for _, brief := range []string{
		"Ship the API. Depends on #21.",
		"Cherry-pick the last commit on main.",
		"Read the PR's description and fix the cache.",
		"carry_pr: 9",
	} {
		if carryAsk.MatchString(brief) {
			t.Errorf("%q does not ask the sandbox to obtain a pull request's commits", brief)
		}
	}

	refusal := "The sandbox holds no git credential, so its agent cannot fetch a pull request's commits mid-session: name `carry_pr` as the pull request's number, which supplies its head in the clone."
	code, msg := refused(t, r, "new_card", toolInput{Title: "Re-land the feed fix", Why: "The board needs it.", Summary: "It builds what the title names. A test checks it.", Body: "Carry pull request #9 to green checks.", Track: policy.TrackDirect, TrackReason: "the fix is known"})
	equal(t, "a carry brief without carry_pr", []any{code, msg}, []any{http.StatusBadRequest, refusal})
	// the proposal judges the brief, so the agent corrects it before Do it
	ck, s := r.loggedIn(t)
	args = `{"body":"Carry pull request #9 to green checks.","title":"Re-land the feed fix","why":"The board needs it.","summary":"It builds what the title names. A test checks it.","track":"direct","track_reason":"the fix is known"}`
	g.replies = [][]string{{call(1, "new_card", args)}, {say("Refused.")}}
	_, events, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"re-land the feed fix"}})
	equal(t, "the proposal of a carry brief without carry_pr", events, []string{
		`tool {"arguments":` + args + `,"duration_ms":0,"name":"new_card","result":"Refused: ` + refusal + cardKept + `"}`, `text {"text":"Refused."}`, `done {}`})

	// carry_pr names an open pull request of the project: one merged, one
	// closed, a number that is an issue and one that is not there are
	// refused at the proposal, the first naming an action the agent has
	r.fg.setPull("/api/v1/repos/sf/code/pulls/10", "closed", true)
	r.fg.setPull("/api/v1/repos/sf/code/pulls/11", "closed", false)
	for _, tc := range []struct {
		carry int64
		why   string
	}{
		{10, "Pull request #10 of sf/code is merged, so its commits are on main already. Leave `carry_pr` out."},
		{11, "Pull request #11 of sf/code is closed. Ask the human to reopen it, or file the card without `carry_pr`."},
		{12, "#12 of sf/code is an issue, not a pull request. Name an open pull request of sf/code in `carry_pr`, or leave `carry_pr` out."},
		{912, "sf/code has no pull request #912. Name an open pull request of sf/code in `carry_pr`, or leave `carry_pr` out."},
	} {
		args := fmt.Sprintf(`{"title":"Re-land the feed fix","why":"The board needs it.","summary":"It builds what the title names. A test checks it.","body":"Carry the pull request to green checks.","track":"direct","track_reason":"the fix is known","carry_pr":%d}`, tc.carry)
		g.replies = [][]string{{call(1, "new_card", args)}, {say("Refused.")}}
		_, events, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"re-land the feed fix"}})
		equal(t, fmt.Sprintf("the proposal carrying #%d", tc.carry), events, []string{
			`tool {"arguments":` + args + `,"duration_ms":0,"name":"new_card","result":"Refused: ` + tc.why + cardKept + `"}`, `text {"text":"Refused."}`, `done {}`})
	}
}

// A card's relative link, in its title or its body, resolves against the
// document repository's whole tree at HEAD, read page by page at the sha
// the first page answers: a link to a plan, or to the root's README.md
// beside docs/README.md, files; a link to no file, or to several, is
// refused at the run and at the proposal. Without a document repository nothing is checked;
// without the docs token, or in a docs outage, the agent's try fails on
// the read and the human's Do it files the card marked unchecked.
func TestChatNewCardRefusesALinkToNoDocument(t *testing.T) {
	// eight entries, four pages of two: README.md, docs, docs/README.md,
	// docs/notes.md, docs/plans, the plan, guide, then guide/notes.md
	docs := map[string]string{"docs/plans/2026-10-14-lane-collapse.md": "# Lane collapse\n", "README.md": "# Read me\n", "docs/README.md": "# Docs\n",
		"docs/notes.md": "# Notes\n", "guide/notes.md": "# Guide notes\n"}
	r, g := newWritesRig(t)
	instructed(t, r.chat, "sf/code", "sebastian", "new_card", "escalate")
	r.ledger.chat = &policy.ChatConfig{DocRepo: "sf/docs"}
	f := withDocs(t, r, docs)
	args := `{"title":"Collapse the lanes","why":"The board needs it.","summary":"It builds what the title names. A test checks it.","body":"Builds [the plan](../plans/2026-10-14-lane-collapse.md) as [the readme](README.md) says.","acceptance":["The board shows no lanes"],"track":"direct","track_reason":"the plan is written","size":"small"}`
	_, done, _ := proposeAndDo(t, r, g, "new_card", args)
	equal(t, "a link to the plan and to the root's README.md", done, ran("new_card", args, "Filed sf/code#41 on track direct."))

	f.treeRefs = nil
	const none = "There is no document ../plans/2026-10-15-none.md."
	code, msg := refused(t, r, "new_card", toolInput{Title: "Collapse the lanes", Why: "The board needs it.", Summary: "It builds what the title names. A test checks it.", Body: "Builds [the plan](../plans/2026-10-15-none.md).", Track: policy.TrackDirect, TrackReason: "the plan is written"})
	equal(t, "a link to no file", []any{code, msg}, []any{http.StatusBadRequest, none})
	equal(t, "the tree's pages, after the first at its sha", f.treeRefs, []string{"HEAD page 1", "c0ffee page 2", "c0ffee page 3", "c0ffee page 4"})
	code, msg = refused(t, r, "new_card", toolInput{Title: "Collapse the lanes by [the plan](../plans/2026-10-15-none.md)", Why: "The board needs it.", Summary: "It builds what the title names. A test checks it.", Body: "Collapse.", Track: policy.TrackDirect, TrackReason: "the plan is written"})
	equal(t, "a link to no file in the title", []any{code, msg}, []any{http.StatusBadRequest, none})
	code, msg = refused(t, r, "new_card", toolInput{Title: "Collapse the lanes", Why: "The board needs it.", Summary: "It builds what the title names. A test checks it.", Body: "Read [the notes](notes.md).", Track: policy.TrackDirect, TrackReason: "the plan is written"})
	equal(t, "a link to two files", []any{code, msg}, []any{http.StatusBadRequest,
		"The link notes.md matches 2 files of the document repository (docs/notes.md, guide/notes.md): name one path from the repository's root."})

	ck, s := r.loggedIn(t)
	args = `{"body":"Builds [the plan](../plans/2026-10-15-none.md).","title":"Collapse the lanes","why":"The board needs it.","summary":"It builds what the title names. A test checks it.","track":"direct","track_reason":"the plan is written"}`
	inAcceptance := `{"acceptance":["The lanes follow [the plan](../plans/2026-10-15-none.md)"],"body":"Collapse the lanes.","title":"Collapse the lanes","why":"The board needs it.","summary":"It builds what the title names. A test checks it.","track":"direct","track_reason":"the plan is written"}`
	g.replies = [][]string{{call(1, "new_card", args, "new_card", inAcceptance)}, {say("Refused.")}}
	_, events, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"collapse the lanes"}})
	equal(t, "the proposals of a link to no file, in the body and in an acceptance item", events, []string{
		`tool {"arguments":` + args + `,"duration_ms":0,"name":"new_card","result":"Refused: ` + none + cardKept + `"}`,
		`tool {"arguments":` + inAcceptance + `,"duration_ms":0,"name":"new_card","result":"Refused: ` + none + cardKept + `"}`, `text {"text":"Refused."}`, `done {}`})

	r, g = newWritesRig(t)
	instructed(t, r.chat, "sf/code", "sebastian", "new_card", "escalate")
	withDocs(t, r, docs)
	args = `{"title":"Collapse the lanes","why":"The board needs it.","summary":"It builds what the title names. A test checks it.","body":"Builds [the plan](../plans/2026-10-15-none.md).","acceptance":["The board shows no lanes"],"track":"direct","track_reason":"the plan is written","size":"small"}`
	_, done, _ = proposeAndDo(t, r, g, "new_card", args)
	equal(t, "a project without a document repository", done, ran("new_card", args, "Filed sf/code#41 on track direct."))

	in := toolInput{Title: "Collapse the lanes", Why: "The board needs it.", Summary: "It builds what the title names. A test checks it.",
		Body: "Builds [the plan](../plans/2026-10-15-none.md).", Acceptance: []string{"The board shows no lanes"}, Track: policy.TrackDirect, TrackReason: "the plan is written"}
	for _, tt := range []struct {
		name   string
		seat   func(r *rig, f *docsFake)
		status int
		msg    string
	}{
		{"a console without the docs token", func(r *rig, _ *docsFake) { r.c.cfg.DocsToken = "" }, http.StatusServiceUnavailable,
			"The brief's links cannot be checked: the console has no access to the project's document repository, as no docs token is set (FORGEJO_DOCS_TOKEN). " +
				"A human who runs the factory must set it."},
		{"a docs outage", func(_ *rig, f *docsFake) { f.failTree = true }, http.StatusBadGateway,
			"The brief's references could not be checked: the documents could not be read, "},
	} {
		r, _ := newWritesRig(t)
		r.ledger.chat = &policy.ChatConfig{DocRepo: "sf/docs"}
		tt.seat(r, withDocs(t, r, docs))
		if code, msg := refused(t, r, "new_card", in); code != tt.status || !strings.HasPrefix(msg, tt.msg) {
			t.Errorf("%s: the agent's try = %d %q, want %d %q", tt.name, code, msg, tt.status, tt.msg)
		}
		before := r.events.count()
		note, err := runTool(t, r, "new_card", "member", in)
		equal(t, tt.name+": the human's Do it", []any{note, fmt.Sprint(err)}, []any{"Filed sf/code#41 on track direct.", "<nil>"})
		if rows := r.events.all()[before:]; len(rows) != 1 || rows[0].Detail["brief_unchecked"] != true {
			t.Errorf("%s: the human's Do it recorded %+v, want one card_filed row marked unchecked", tt.name, rows)
		}
	}
}

// set_autonomy without a queue cap keeps the project's: its proposal
// names the cap that stays, 5 from the project file, and carries none;
// with a cap it names the new one. Each carries the level and the cap it
// was offered on, manual and 5.
func TestChatSetAutonomyKeepsTheCap(t *testing.T) {
	r, g := newWritesRig(t)
	r.ledger.files = map[string]policy.ProjectConfig{"ai-software-factory-code": {Repository: "sf/code", MergeRule: "human", QueueCap: 5}}
	ck, s := r.loggedIn(t)
	g.replies = [][]string{{fetchCall(1, "set_autonomy", `{"autonomy":"assisted"}`, "set_autonomy", `{"autonomy":"assisted","queue_cap":3}`)}}
	_, events, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"go assisted"}})
	equal(t, "proposals", events, []string{
		schemaEvent(t, r, "ai-software-factory-code", "set_autonomy"),
		`proposal {"arguments":{"autonomy":"assisted","seen":"manual 5"},"description":"Set the autonomy level, autonomy assisted, queue cap 5 stays","expires":"EXPIRES","id":"TOKEN","tool":"set_autonomy"}`,
		`proposal {"arguments":{"autonomy":"assisted","queue_cap":3,"seen":"manual 5"},"description":"Set the autonomy level, autonomy assisted, queue cap 3","expires":"EXPIRES","id":"TOKEN","tool":"set_autonomy"}`,
		`done {}`})
}

// set_pool, always confirmed, changes the project file's escalation pool
// money as the approver's merged pull request and records one
// pool_changed row naming the human; a top-up grows the money the file
// sets, and a top-up of money the file does not set refuses at the
// proposal, before a write.
func TestChatSetPool(t *testing.T) {
	r, g := newWritesRig(t)
	r.ledger.files = map[string]policy.ProjectConfig{"ai-software-factory-code": {Repository: "sf/code", MergeRule: "human"}}
	infra := withInfra(t, r)
	head := "# the code project\nrepository: sf/code\nmerge_rule: human\nautonomy: assisted\nbudget:\n  month_eur: 10\n  task_max_eur: 4\nescalation:\n  pool:\n    eur: 20\n"
	infra.files = map[string]string{"factory/projects/ai-software-factory-code.yaml": head}
	next := 25.0
	r.c.cfg.PolicyReload = func(context.Context) error {
		r.ledger.files["ai-software-factory-code"] = policy.ProjectConfig{Repository: "sf/code", MergeRule: "human",
			Budget: &policy.ProjectBudget{MonthEUR: 10}, Escalation: &policy.Escalation{Pool: policy.Draw{EUR: next}}}
		return nil
	}
	args := `{"action":"set","eur":25,"reason":"the findings cost money"}`
	_, done, _ := proposeAndDo(t, r, g, "set_pool", args)
	equal(t, "set", done, ran("set_pool", args,
		"The pool of ai-software-factory-code is 25.00 EUR now, was 20.00 EUR: sf/infra#12 carries the change and the policy in force holds it."))
	if got, _ := infra.contents[len(infra.contents)-1].body["message"].(string); !strings.HasPrefix(got, "Project ai-software-factory-code: escalation pool 25.00 EUR\n") || !strings.Contains(got, "Factory-Role: chat\n") {
		t.Errorf("the commit's message = %q", got)
	}
	rows := r.events.all()
	e := rows[len(rows)-1]
	equal(t, "the event", []any{e.Kind, e.Actor}, []any{factoryd.EventPoolChanged, "sebastian"})
	equal(t, "the event's detail", e.Detail, map[string]any{"action": "set", "from_eur": 20.0, "confirmed_eur": 25.0, "to_eur": 25.0,
		"reason": "the findings cost money", "pr": "sf/infra#12"})

	// a top-up grows the standing pool and keeps the file's other caps
	infra.files["factory/projects/ai-software-factory-code.yaml"] = strings.Replace(head, "eur: 20", "eur: 25", 1)
	next = 30.0
	args = `{"action":"top_up","eur":5,"reason":"a second finding"}`
	_, done, _ = proposeAndDo(t, r, g, "set_pool", args)
	equal(t, "top up", done, ran("set_pool", args,
		"The pool of ai-software-factory-code is 30.00 EUR now, was 25.00 EUR: sf/infra#12 carries the change and the policy in force holds it."))
	if got, _ := infra.contents[len(infra.contents)-1].body["message"].(string); !strings.HasPrefix(got, "Project ai-software-factory-code: escalation pool +5.00 EUR\n") {
		t.Errorf("the top-up's message = %q", got)
	}
	rows = r.events.all()
	equal(t, "the top-up's detail", rows[len(rows)-1].Detail, map[string]any{"action": "top_up", "from_eur": 25.0, "confirmed_eur": 5.0, "to_eur": 30.0,
		"reason": "a second finding", "pr": "sf/infra#12"})

	// a top-up of money the file does not set refuses at the proposal,
	// before anything writes: the pool's money is the policy's
	infra.files["factory/projects/ai-software-factory-code.yaml"] = "# the code project\nrepository: sf/code\nmerge_rule: human\n"
	args = `{"action":"top_up","eur":5,"reason":"no money of its own"}`
	ck, s := r.loggedIn(t)
	g.replies = [][]string{{call(1, "set_pool", args)}, {say("Refused.")}}
	_, events, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"top the pool up"}})
	equal(t, "the refusal", events, []string{
		`tool {"arguments":` + args + `,"duration_ms":0,"name":"set_pool","result":"Refused: projects/ai-software-factory-code.yaml sets no escalation.pool.eur, so the pool's money is the policy's: set the pool instead of a top-up"}`,
		`text {"text":"Refused."}`, `done {}`})
	args = `{"action":"set","eur":25,"reason":"no bounds"}`

	// a project file of no YAML — an empty one, or one of whitespace
	// alone — refuses at the proposal too, not a panic
	for _, empty := range []string{"", " \n\t "} {
		infra.files["factory/projects/ai-software-factory-code.yaml"] = empty
		g.replies = [][]string{{call(1, "set_pool", args)}, {say("Refused.")}}
		_, events, _ = chatPost(t, r, ck, s, chatPath, url.Values{"message": {"set the pool"}})
		equal(t, "the empty file's refusal", events, []string{
			`tool {"arguments":` + args + `,"duration_ms":0,"name":"set_pool","result":"Refused: projects/ai-software-factory-code.yaml holds no YAML the pool can read: a policy PR corrects it"}`,
			`text {"text":"Refused."}`, `done {}`})
	}
	if len(infra.contents) != 2 || len(infra.pulls) != 2 || len(infra.merges) != 2 {
		t.Fatalf("the refusals aside, %d commits, %d pull requests, %d merges", len(infra.contents), len(infra.pulls), len(infra.merges))
	}
}

// set_pool is an approver's: a writer of the project's code who approves
// nothing has the call refused with the rule's words.
func TestChatSetPoolNeedsAnApprover(t *testing.T) {
	r, _, g := newChatRig(t)
	members(r)
	ck, s := memberLogin(t, r, "controller")
	args := `{"action":"set","eur":25,"reason":"the findings cost money"}`
	g.replies = [][]string{{call(1, "set_pool", args)}, {say("Refused.")}}
	_, events, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"set a pool"}})
	equal(t, "the refusal", events, []string{
		`tool {"arguments":` + args + `,"duration_ms":0,"name":"set_pool","result":"Refused: Only the approvers of project ai-software-factory-code may change the escalation pool."}`,
		`text {"text":"Refused."}`, `done {}`})
}

// poolChatRig is the writes rig with the project's file on infra's main
// holding an escalation pool of standing EUR, the loaded policy's pool at
// standing and the reload that lands it, and a month's draws of used EUR.
func poolChatRig(t *testing.T, standing, used float64) (*rig, *chatGateway, *infraFake) {
	t.Helper()
	r, g := newWritesRig(t)
	head := "# the code project\nrepository: sf/code\nmerge_rule: human\nautonomy: assisted\nbudget:\n  month_eur: 10\n  task_max_eur: 4\nescalation:\n  pool:\n    eur: " +
		strings.Replace(fmt.Sprintf("%.2f", standing), ".00", "", 1) + "\n"
	r.ledger.files = map[string]policy.ProjectConfig{"ai-software-factory-code": {Repository: "sf/code", MergeRule: "human",
		Budget: &policy.ProjectBudget{MonthEUR: 10}, Escalation: &policy.Escalation{Pool: policy.Draw{EUR: standing}}}}
	r.drawn = policy.Draw{EUR: used}
	infra := withInfra(t, r)
	infra.files = map[string]string{"factory/projects/ai-software-factory-code.yaml": head}
	return r, g, infra
}

// mustPolicy is the rig's policy in force.
func mustPolicy(t *testing.T, r *rig) policy.Version {
	t.Helper()
	v, ok, err := r.ledger.CurrentPolicy(t.Context())
	if err != nil || !ok {
		t.Fatalf("CurrentPolicy = %v, %v", ok, err)
	}
	return v
}

// poolReload lands EUR e as the loaded policy's pool.
func poolChatReload(r *rig, e float64) {
	r.c.cfg.PolicyReload = func(context.Context) error {
		r.ledger.files["ai-software-factory-code"].Escalation.Pool.EUR = e
		return nil
	}
}

// A pool proposal is the member's to confirm: the turn captures the
// change — the project file's blob, its standing pool, the call's
// operation, amount and reason — and writes nothing until they press Do
// it; their corrected amount, the one thing a press may change, reaches
// the guarded writer as their own action, and the row names them.
func TestPoolProposal(t *testing.T) {
	r, g, infra := poolChatRig(t, 8, 3)
	poolChatReload(r, 12)
	ck, s := r.loggedIn(t)
	args := `{"action":"set","eur":10,"reason":"Allow two small verified follow-ups"}`
	g.replies = [][]string{{fetchCall(1, "set_pool", args)}}
	_, events, tokens := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"a pool for the findings"}})
	equal(t, "the proposal", events, []string{
		schemaEvent(t, r, "ai-software-factory-code", "set_pool"),
		`proposal {"arguments":{"action":"set","eur":10,"reason":"Allow two small verified follow-ups"},` +
			`"description":"Set the pool, the pool stands at 8.00 EUR, set it at 10.00 EUR, reason Allow two small verified follow-ups, it would stand at 10.00 EUR",` +
			`"expires":"EXPIRES","id":"TOKEN","pool":{"action":"set","eur":10,"from_eur":8,"to_eur":10,"reason":"Allow two small verified follow-ups"},` +
			`"tool":"set_pool"}`,
		`done {}`})
	if len(tokens) != 1 {
		t.Fatalf("the turn proposed %v", tokens)
	}
	if len(infra.contents) != 0 || len(infra.pulls) != 0 || len(infra.merges) != 0 {
		t.Fatalf("nothing writes before the confirmation: %d commits, %d pull requests, %d merges", len(infra.contents), len(infra.pulls), len(infra.merges))
	}
	_, done, _ := chatPostRaw(t, r, ck, s, chatPath+"/proposals/"+tokens[0], `{"correction":{"eur":12}}`)
	equal(t, "the corrected Do it", done, ran("set_pool", `{"action":"set","eur":12,"reason":"Allow two small verified follow-ups"}`,
		"The pool of ai-software-factory-code is 12.00 EUR now, was 8.00 EUR: sf/infra#12 carries the change and the policy in force holds it."))
	if got, _ := infra.contents[0].body["message"].(string); !strings.HasPrefix(got, "Project ai-software-factory-code: escalation pool 12.00 EUR\n") {
		t.Errorf("the commit's message = %q", got)
	}
	var content string
	if files, ok := infra.contents[0].body["files"].([]any); ok {
		if f, ok := files[0].(map[string]any); ok {
			content, _ = f["content"].(string)
		}
	}
	if raw, err := base64.StdEncoding.DecodeString(content); err != nil || !strings.Contains(string(raw), "\n    eur: 12\n") {
		t.Errorf("the project file the guarded writer committed holds %q (err %v)", content, err)
	}
	rows := r.events.all()
	e := rows[len(rows)-1]
	equal(t, "the event", []any{e.Kind, e.Actor}, []any{factoryd.EventPoolChanged, "sebastian"})
	equal(t, "the event's detail", e.Detail, map[string]any{"action": "set", "from_eur": 8.0, "confirmed_eur": 12.0, "to_eur": 12.0,
		"reason": "Allow two small verified follow-ups", "pr": "sf/infra#12"})

	// the typed pool press's outcomes: each refusal is a real HTTP status
	// with its exact wording and no refused write; a valid stale press
	// consumes the token and its replay is 404; pending 503 and repair 500
	// identify the already-merged PR, consume once and replay 404 with no
	// second PR
	head := "# the code project\nrepository: sf/code\nmerge_rule: human\nautonomy: assisted\nbudget:\n  month_eur: 10\n  task_max_eur: 4\nescalation:\n  pool:\n    eur: 12\n"
	tableHead := "# the code project\nrepository: sf/code\nmerge_rule: human\nautonomy: assisted\nbudget:\n  month_eur: 10\n  task_max_eur: 4\nescalation:\n  pool:\n    eur: 8\n"
	infra.mu.Lock()
	infra.files["factory/projects/ai-software-factory-code.yaml"] = head
	infra.shas = map[string]string{"factory/projects/ai-software-factory-code.yaml": "blob1"}
	infra.mu.Unlock()
	r.ledger.files["ai-software-factory-code"].Escalation.Pool.EUR = 12
	poolChatReload(r, 12)
	seedFetch(t, r.chat, "sf/code", "sebastian", "set_pool")
	for _, row := range []struct {
		name   string
		seat   func(*testing.T)
		code   int
		body   string
		writes int // commits added by this press alone
	}{
		{"stale source 409", func(t *testing.T) {
			infra.mu.Lock()
			infra.shas["factory/projects/ai-software-factory-code.yaml"] = "blob2"
			infra.mu.Unlock()
		}, http.StatusConflict,
			"projects/ai-software-factory-code.yaml changed since the change was proposed (its blob is now blob2): read it again and propose the change anew",
			0},
		{"candidate refusal 422", func(t *testing.T) {
			infra.mu.Lock()
			infra.shas["factory/projects/ai-software-factory-code.yaml"] = "blob1"
			infra.mu.Unlock()
			r.c.cfg.CheckChange = func(context.Context, map[string][]byte) ([]string, error) {
				return []string{"escalation: card_draw.eur 4 is above pool.eur 3"}, nil
			}
		}, http.StatusUnprocessableEntity,
			"The project file would not load: escalation: card_draw.eur 4 is above pool.eur 3",
			0},
		{"unreadable block 409", func(t *testing.T) {
			r.c.cfg.CheckChange = func(context.Context, map[string][]byte) ([]string, error) { return nil, nil }
			infra.mu.Lock()
			infra.files["factory/projects/ai-software-factory-code.yaml"] = "# a broken block\nescalation: always\n"
			infra.mu.Unlock()
		}, http.StatusConflict,
			"projects/ai-software-factory-code.yaml holds an escalation block the pool cannot read: a policy PR corrects it",
			0},
		{"pending 503", func(t *testing.T) {
			r.c.cfg.PolicyReload = func(context.Context) error { return nil }
		}, http.StatusServiceUnavailable,
			"The pool change is merged as sf/infra#12, but the policy in force still holds the pool of ai-software-factory-code at 8.00 EUR: the loader picks the merge up on its next poll. The change is recorded, and the pool stays 8.00 EUR until the policy holds 12.00 EUR.",
			1},
		{"repair 500", func(t *testing.T) {
			r.c.cfg.PolicyReload = func(context.Context) error {
				r.ledger.files["ai-software-factory-code"].Escalation.Pool.EUR = 12
				return nil
			}
			r.events.fail = errors.New("the events store is down")
		}, http.StatusInternalServerError,
			"The pool change is merged as sf/infra#12, but its record could not be written: the events store is down. The change stands, so do not repeat it. The missing record: set from 8.00 EUR, confirmed 12.00 EUR, to 12.00 EUR, reason \"Allow two small verified follow-ups\".",
			1},
	} {
		t.Run(row.name, func(t *testing.T) {
			infra.mu.Lock()
			infra.files["factory/projects/ai-software-factory-code.yaml"] = tableHead
			infra.shas = map[string]string{"factory/projects/ai-software-factory-code.yaml": "blob1"}
			infra.mu.Unlock()
			r.ledger.files["ai-software-factory-code"].Escalation.Pool.EUR = 8
			r.c.cfg.CheckChange = func(context.Context, map[string][]byte) ([]string, error) { return nil, nil }
			g.replies = [][]string{{call(1, "set_pool", `{"action":"set","eur":10,"reason":"Allow two small verified follow-ups"}`)}}
			_, _, tokens := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"a pool for the findings"}})
			row.seat(t)
			// a landed press commits, opens and merges one pull request;
			// a refused press touches nothing
			before, pullsBefore, mergesBefore := len(infra.contents), len(infra.pulls), len(infra.merges)
			if code, body, _ := chatPostRaw(t, r, ck, s, chatPath+"/proposals/"+tokens[0], `{"correction":{"eur":12}}`); code != row.code || body[0] != row.body {
				t.Fatalf("%s = %d %q, want %d %q", row.name, code, body, row.code, row.body)
			}
			if got, prs, mrg := len(infra.contents)-before, len(infra.pulls)-pullsBefore, len(infra.merges)-mergesBefore; got != row.writes || prs != row.writes || mrg != row.writes {
				t.Fatalf("%s wrote %d commits, %d pull requests, %d merges, want %d each", row.name, got, prs, mrg, row.writes)
			}
			pressed, pulls, merges := len(infra.contents), len(infra.pulls), len(infra.merges)
			if code, _, _ := chatPost(t, r, ck, s, chatPath+"/proposals/"+tokens[0], nil); code != http.StatusNotFound {
				t.Fatalf("%s replay = %d, want 404", row.name, code)
			}
			if len(infra.contents) != pressed || len(infra.pulls) != pulls || len(infra.merges) != merges {
				t.Fatalf("%s replay wrote again: %d commits, %d pull requests, %d merges, want %d, %d, %d",
					row.name, len(infra.contents), len(infra.pulls), len(infra.merges), pressed, pulls, merges)
			}
		})
	}
	r.events.fail = nil
}

// bindFailChat fails the current-conversation read of the Chat it wraps,
// so a press whose proposal holds no thread answers the read's refusal.
type bindFailChat struct{ Chat }

func (bindFailChat) CurrentConversation(context.Context, string, string) (int64, error) {
	return 0, errors.New("the store is down")
}

// The pool's confirmation is the member's press and only theirs: full
// auto and a custom confirm list that leaves set_pool out still propose
// the call instead of running it, a human who writes the project's code
// nothing gets the route's 403, another member's press is 403 and leaves
// the proposal for its owner, an expired or used one is 404, and a wrong
// correction — malformed, a forbidden field, an amount the pool cannot
// take, a press against another tool's proposal — is 400 with the
// proposal left usable. A revoked approver's and an unbindable thread's
// press write nothing. The row's actor is the pressing member's, from
// the session alone.
func TestPoolProposalAccess(t *testing.T) {
	r, g, infra := poolChatRig(t, 10, 3)
	members(r)
	r.ledger.files["ai-software-factory-code"] = policy.ProjectConfig{Repository: "sf/code", MergeRule: policy.MergeAuto,
		Autonomy: policy.AutonomyAutonomous, Budget: &policy.ProjectBudget{MonthEUR: 10}, Escalation: &policy.Escalation{Pool: policy.Draw{EUR: 10}}}
	r.repoWriters["sf/code"] = append(r.repoWriters["sf/code"], "anna")
	r.forgetWriters()
	poolChatReload(r, 11)
	setArgs := `{"action":"set","eur":10,"reason":"the findings cost money"}`

	// at full auto the call still proposes; nothing runs
	ck, s := memberLogin(t, r, "alice")
	g.replies = [][]string{{fetchCall(1, "set_pool", setArgs)}}
	_, events, tokens := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"a pool for the findings"}})
	equal(t, "the proposal at full auto", events, []string{
		schemaEvent(t, r, "ai-software-factory-code", "set_pool"),
		`proposal {"arguments":` + setArgs + `,"description":"Set the pool, the pool stands at 10.00 EUR, set it at 10.00 EUR, reason the findings cost money, it would stand at 10.00 EUR",` +
			`"expires":"EXPIRES","id":"TOKEN","pool":{"action":"set","eur":10,"from_eur":10,"to_eur":10,"reason":"the findings cost money"},` +
			`"tool":"set_pool"}`,
		`done {}`})

	// a custom confirm list that leaves set_pool out proposes it too: the
	// member alone decides the pool's money
	req := httptest.NewRequest(http.MethodPost, chatPath, nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, s))
	custom := &turn{c: r.c, r: req, a: actor{s: s, repository: "sf/code", via: factoryd.ViaChat}, owner: "alice",
		p: factoryd.Project{Name: "ai-software-factory-code", Repository: "sf/code"}, cfg: policy.ChatConfig{Confirm: []string{}}}
	custom.stream(func(string) error { return nil }, nil)
	fetchIn(t, custom, "set_pool")
	result, customToken, customCode := custom.call(factoryd.OperatorCall{ID: "call_1", Name: "set_pool", Arguments: setArgs})
	if customToken == "" || customCode != 0 || result != "Proposed to alice: Set the pool, the pool stands at 10.00 EUR, set it at 10.00 EUR, reason the findings cost money, it would stand at 10.00 EUR. Nothing runs until they press Do it." {
		t.Fatalf("a custom confirm list that omits set_pool: %q %q %d", result, customToken, customCode)
	}

	// a member who writes the project's code nothing does not even reach
	// the proposal
	bk, bs := memberLogin(t, r, "bob")
	if code, body, _ := chatPostRaw(t, r, bk, bs, chatPath+"/proposals/"+customToken, `{"correction":{"eur":11}}`); code != http.StatusForbidden ||
		body[0] != "you write no project of ai-software-factory-code" {
		t.Fatalf("bob's corrected Do it = %d %q, want 403", code, body)
	}

	// another member's press is 403 and leaves the proposal for its owner
	ak, as := memberLogin(t, r, "anna")
	if code, body, _ := chatPost(t, r, ak, as, chatPath+"/proposals/"+customToken, nil); code != http.StatusForbidden ||
		body[0] != "It is another human's." {
		t.Fatalf("anna's Do it of alice's proposal = %d %q, want 403", code, body)
	}
	if p, ok := r.chat.proposal(customToken); !ok || !p.used.IsZero() {
		t.Fatalf("anna's press spent alice's proposal: %+v", p)
	}
	if code, _, _ := chatPostRaw(t, r, ck, s, chatPath+"/proposals/"+customToken, `{"correction":{"eur":11}}`); code != http.StatusOK {
		t.Fatalf("alice's own corrected Do it after anna's = %d, want 200", code)
	}
	if code, _, _ := chatPost(t, r, ck, s, chatPath+"/proposals/"+customToken, nil); code != http.StatusNotFound {
		t.Fatalf("the used proposal's replay = %d, want 404", code)
	}

	// an expired proposal is gone the same way
	g.replies = [][]string{{call(1, "set_pool", setArgs)}}
	_, _, tokens = chatPost(t, r, ck, s, chatPath, url.Values{"message": {"a pool again"}})
	expired := tokens[0]
	r.chat.mu.Lock()
	for _, p := range r.chat.proposals {
		if p.Token == expired {
			p.ExpiresAt = time.Now().Add(-time.Second)
		}
	}
	r.chat.mu.Unlock()
	if code, _, _ := chatPost(t, r, ck, s, chatPath+"/proposals/"+expired, nil); code != http.StatusNotFound {
		t.Fatalf("the expired proposal's press = %d, want 404", code)
	}

	// a wrong correction is 400 with its exact words and leaves the
	// proposal usable
	g.replies = [][]string{{call(1, "set_pool", setArgs)}}
	_, _, tokens = chatPost(t, r, ck, s, chatPath, url.Values{"message": {"a pool once more"}})
	wrong := []struct {
		body string
		want string
	}{
		{`{"correction":{"eur":"12"}}`, `The correction is one JSON object {"correction":{"eur":12}} and nothing else.`},
		{`{"correction":null}`, `The correction is one JSON object {"correction":{"eur":12}} and nothing else.`},
		{`{"correction":{"eur":12,"reason":"x"}}`, `The correction is one JSON object {"correction":{"eur":12}} and nothing else.`},
		{`{"correction":{"eur":12,"actor":"eve"}}`, `The correction is one JSON object {"correction":{"eur":12}} and nothing else.`},
		{`{"correction":{"eur":12,"eur":13}}`, `The correction is one JSON object {"correction":{"eur":12}} and nothing else.`},
		{`{"correction":{"eur":12}} trailing`, `The correction is one JSON object {"correction":{"eur":12}} and nothing else.`},
		{`{"eur":12}`, `The correction is one JSON object {"correction":{"eur":12}} and nothing else.`},
		{`{"correction":{"eur":1e999}}`, "a pool change's amount is a finite number in EUR"},
		{`{"correction":{"eur":12.005}}`, "a pool change's amount is whole cents"},
		{`{"correction":{"eur":-3}}`, "a set takes an amount above 0 EUR: a pool of 0 takes the policy's figure"},
		{`{"correction":{"eur":900000000001}}`, "a pool change's amount is too large"},
		{strings.Repeat(" ", 8<<10) + `{"correction":{"eur":12}}`, "The correction's body is over 8192 bytes. Press the proposal again."},
	}
	for _, w := range wrong {
		if code, body, _ := chatPostRaw(t, r, ck, s, chatPath+"/proposals/"+tokens[0], w.body); code != http.StatusBadRequest || body[0] != w.want {
			t.Errorf("the correction %s = %d %q, want 400 %q", w.body, code, body, w.want)
		}
	}
	if p, ok := r.chat.proposal(tokens[0]); !ok || !p.used.IsZero() {
		t.Fatalf("the wrong corrections spent the proposal: %+v", p)
	}
	if code, _, _ := chatPostRaw(t, r, ck, s, chatPath+"/proposals/"+tokens[0], `{"correction":{"eur":11}}`); code != http.StatusOK {
		t.Fatalf("the proposal's own corrected Do it after the wrong ones = %d, want 200", code)
	}
	rows := r.events.all()
	e := rows[len(rows)-1]
	equal(t, "the event", []any{e.Kind, e.Actor}, []any{factoryd.EventPoolChanged, "alice"})

	// a press against another tool's proposal corrects nothing
	g.replies = [][]string{{fetchCall(1, "set_autonomy", `{"autonomy":"assisted"}`)}}
	_, _, tokens = chatPost(t, r, ck, s, chatPath, url.Values{"message": {"go assisted"}})
	if code, body, _ := chatPostRaw(t, r, ck, s, chatPath+"/proposals/"+tokens[0], `{"correction":{"eur":11}}`); code != http.StatusBadRequest ||
		body[0] != "A set_autonomy proposal takes no correction: only the pool's amount may be corrected." {
		t.Fatalf("the correction of a set_autonomy proposal = %d %q, want 400", code, body)
	}

	// a revoked approver's press answers a real pre-stream 403 with zero
	// writes: the authority the proposal-time admission granted was
	// revoked since, and the typed press refuses it before anything runs
	g.replies = [][]string{{call(1, "set_pool", setArgs)}}
	_, _, tokens = chatPost(t, r, ck, s, chatPath, url.Values{"message": {"a pool once more"}})
	r.ledger.approvers = nil
	if code, body, _ := chatPostRaw(t, r, ck, s, chatPath+"/proposals/"+tokens[0], `{"correction":{"eur":11}}`); code != http.StatusForbidden ||
		body[0] != "Only the approvers of project ai-software-factory-code may change the escalation pool." {
		t.Fatalf("the revoked approver's press = %d %q, want 403", code, body)
	}

	// a press whose thread cannot bind writes nothing: the bind runs
	// before the press's write, so the store's refusal answers the press
	// and the pool stands until a new proposal
	r.ledger.approvers = []string{"alice"}
	g.replies = [][]string{{call(1, "set_pool", setArgs)}}
	_, _, tokens = chatPost(t, r, ck, s, chatPath, url.Values{"message": {"a pool once more"}})
	r.chat.mu.Lock()
	for _, p := range r.chat.proposals {
		if p.Token == tokens[0] {
			p.Conversation = 0
		}
	}
	r.chat.mu.Unlock()
	plain, commits, pulls, merges := r.c.cfg.Chat, len(infra.contents), len(infra.pulls), len(infra.merges)
	r.c.cfg.Chat = bindFailChat{plain}
	code, body, _ := chatPostRaw(t, r, ck, s, chatPath+"/proposals/"+tokens[0], `{"correction":{"eur":11}}`)
	r.c.cfg.Chat = plain
	if code != http.StatusInternalServerError || body[0] != "cannot read the conversation" {
		t.Fatalf("the press of a thread that cannot bind = %d %q, want 500", code, body)
	}
	if len(infra.contents) != commits || len(infra.pulls) != pulls || len(infra.merges) != merges {
		t.Fatalf("the press of a thread that cannot bind wrote: %d commits, %d pull requests, %d merges, want %d, %d, %d",
			len(infra.contents), len(infra.pulls), len(infra.merges), commits, pulls, merges)
	}
	if len(infra.contents) != 2 || len(infra.pulls) != 2 || len(infra.merges) != 2 {
		t.Fatalf("the refusals aside, %d commits, %d pull requests, %d merges", len(infra.contents), len(infra.pulls), len(infra.merges))
	}
}

// A corrected top-up grows the standing pool by the corrected amount
// alone and the month's draws stand; a project file that moved since the
// proposal answers 409 without a write — the attempt was valid, its token
// is spent — and the replay is 404. An ask's bound pool choice runs the
// same captured change on one press: the binding stores the offer's
// capture — operation, reason, source and pool — and the press confirms
// it in the original conversation, no second proposal, no model turn, no
// fresh read; a file that moved since the offer answers 409 with no
// rebase, its attempt spent, and the replay is 404.
func TestPoolProposalTopUp(t *testing.T) {
	r, g, infra := poolChatRig(t, 10, 3)
	instructed(t, r.chat, "sf/code", "sebastian", "new_card", "escalate")
	poolChatReload(r, 14)
	ck, s := r.loggedIn(t)
	args := `{"action":"top_up","eur":5,"reason":"a second finding"}`
	g.replies = [][]string{{fetchCall(1, "set_pool", args)}}
	_, events, tokens := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"top the pool up"}})
	equal(t, "the proposal", events, []string{
		schemaEvent(t, r, "ai-software-factory-code", "set_pool"),
		`proposal {"arguments":` + args + `,` +
			`"description":"Set the pool, the pool stands at 10.00 EUR, top it up by 5.00 EUR, reason a second finding, it would stand at 15.00 EUR",` +
			`"expires":"EXPIRES","id":"TOKEN","pool":{"action":"top_up","eur":5,"from_eur":10,"to_eur":15,"reason":"a second finding"},` +
			`"tool":"set_pool"}`,
		`done {}`})
	_, done, _ := chatPostRaw(t, r, ck, s, chatPath+"/proposals/"+tokens[0], `{"correction":{"eur":4}}`)
	equal(t, "the corrected top-up", done, ran("set_pool", `{"action":"top_up","eur":4,"reason":"a second finding"}`,
		"The pool of ai-software-factory-code is 14.00 EUR now, was 10.00 EUR: sf/infra#12 carries the change and the policy in force holds it."))
	rows := r.events.all()
	e := rows[len(rows)-1]
	equal(t, "the event's detail", e.Detail, map[string]any{"action": "top_up", "from_eur": 10.0, "confirmed_eur": 4.0, "to_eur": 14.0,
		"reason": "a second finding", "pr": "sf/infra#12"})
	if pl := r.c.ProjectPool(t.Context(), mustPolicy(t, r), factoryd.Project{Name: "ai-software-factory-code", Repository: "sf/code"}, time.Now()); pl.Drawn != (policy.Draw{EUR: 3}) || pl.Pool.EUR != 14 {
		t.Errorf("the pool after the top-up = %+v, want 3 EUR drawn of 14", pl)
	}

	// a project file that moved since the proposal refuses without a
	// write and consumes the token
	g.replies = [][]string{{call(1, "set_pool", args)}}
	_, _, tokens = chatPost(t, r, ck, s, chatPath, url.Values{"message": {"top the pool up again"}})
	infra.shas = map[string]string{"factory/projects/ai-software-factory-code.yaml": "blob2"}
	if code, body, _ := chatPostRaw(t, r, ck, s, chatPath+"/proposals/"+tokens[0], `{"correction":{"eur":4}}`); code != http.StatusConflict ||
		body[0] != "projects/ai-software-factory-code.yaml changed since the change was proposed (its blob is now blob2): read it again and propose the change anew" {
		t.Fatalf("the changed file's Do it = %d %q, want 409", code, body)
	}
	if len(infra.contents) != 1 || len(infra.pulls) != 1 || len(infra.merges) != 1 {
		t.Fatalf("the stale proposal wrote: %d commits, %d pull requests, %d merges", len(infra.contents), len(infra.pulls), len(infra.merges))
	}
	if code, _, _ := chatPost(t, r, ck, s, chatPath+"/proposals/"+tokens[0], nil); code != http.StatusNotFound {
		t.Fatalf("the stale attempt's replay = %d, want 404", code)
	}

	// the ask-bound pool choice carries the offer's capture: one press
	// of it confirms the change in the original conversation, as the
	// member's own session, and the row names them
	bound := `{"ask":"Top the escalation pool up by 4 EUR?","choices":["top it up by 4 EUR","hold"],"tool":"set_pool","args":{"action":"top_up","eur":4,"reason":"a second finding"},"choice":"top it up by 4 EUR"}`
	askRow := func() (id int64, token string) {
		t.Helper()
		rows, err := r.chat.ChatMessages(t.Context(), "sf/code", "sebastian", 1, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range rows {
			if m.Kind == factoryd.MessageAsk {
				id, token = m.ID, m.Proposal
			}
		}
		if id == 0 || token == "" {
			t.Fatalf("no bound ask row among %d rows", len(rows))
		}
		return
	}
	g.replies = [][]string{{call(1, "ask", bound)}}
	_, events, _ = chatPost(t, r, ck, s, chatPath, url.Values{"message": {"offer the top-up for my press"}})
	equal(t, "the bound ask", events, []string{
		`tool {"arguments":` + bound + `,"duration_ms":0,"name":"ask","result":"Asked the human. This turn ends. Pressing “top it up by 4 EUR” runs Set the pool, the pool stands at 10.00 EUR, top it up by 4.00 EUR, reason a second finding, it would stand at 14.00 EUR. If another press or a message in this thread answers the ask first, nothing runs."}`,
		`done {}`})
	ask, token := askRow()
	if p, ok := r.chat.proposal(token); !ok || p.Choice != "top it up by 4 EUR" || p.Login != "sebastian" || p.Conversation != 1 ||
		p.Pool == nil || p.Pool.Action != poolTopUp || p.Pool.Reason != "a second finding" ||
		p.Pool.Source != "blob2" || p.Pool.From != 1000 || p.Pool.EUR != 4 {
		t.Fatalf("the ask binding's capture = %+v", p)
	}
	g.replies = nil
	code, events, _ := chatPost(t, r, ck, s, chatPath+"/answer", url.Values{"conversation": {"1"}, "message": {strconv.FormatInt(ask, 10)}, "choice": {"top it up by 4 EUR"}})
	if code != http.StatusOK {
		t.Fatalf("the bound press = %d: %v", code, events)
	}
	const landed = "The pool of ai-software-factory-code is 14.00 EUR now, was 10.00 EUR: sf/infra#12 carries the change and the policy in force holds it."
	equal(t, "the one-click confirmation", events, []string{
		`tool {"arguments":{"action":"top_up","eur":4,"reason":"a second finding"},"duration_ms":0,"name":"set_pool","result":"` + landed + `"}`,
		`applied {"result":"` + landed + `","tool":"set_pool"}`, `done {}`})
	if n := len(g.calls()); n != 3 {
		t.Fatalf("%d model calls, want the offers' alone: the press confirmed the change in code", n)
	}
	if got, _ := infra.contents[1].body["message"].(string); !strings.HasPrefix(got, "Project ai-software-factory-code: escalation pool +4.00 EUR\n") {
		t.Errorf("the press's commit message = %q", got)
	}
	rows = r.events.all()
	e = rows[len(rows)-1]
	equal(t, "the press's row", []any{e.Kind, e.Actor}, []any{factoryd.EventPoolChanged, "sebastian"})
	equal(t, "the press's detail", e.Detail, map[string]any{"action": "top_up", "from_eur": 10.0, "confirmed_eur": 4.0, "to_eur": 14.0,
		"reason": "a second finding", "pr": "sf/infra#12"})

	// a bound offer whose file moved since the offer refuses its press,
	// nothing written and nothing rebased onto the moved file: the
	// refusal lands as the press's do- row with its 409, which the human
	// sees and the agent's turn reads at once; the binding is spent, and
	// a second press hears the ask is answered
	refusedPress := func(blob string) {
		t.Helper()
		refused := "Refused: projects/ai-software-factory-code.yaml changed since the change was proposed (its blob is now " + blob +
			"): read it again and propose the change anew"
		code, events, _ := chatPost(t, r, ck, s, chatPath+"/answer", url.Values{"conversation": {"1"}, "message": {strconv.FormatInt(ask, 10)}, "choice": {"top it up by 4 EUR"}})
		if code != http.StatusOK {
			t.Fatalf("the refused bound press = %d: %v", code, events)
		}
		equal(t, "the refused bound press", events, []string{
			`tool {"arguments":{"action":"top_up","eur":4,"reason":"a second finding"},"duration_ms":0,"name":"set_pool","result":"` + refused + `"}`,
			`text {"text":"The file moved: I read it again."}`, `done {}`})
		if len(infra.contents) != 2 || len(infra.pulls) != 2 || len(infra.merges) != 2 {
			t.Fatalf("the refused bound press wrote: %d commits, %d pull requests, %d merges", len(infra.contents), len(infra.pulls), len(infra.merges))
		}
		rows, _ := r.chat.ChatMessages(t.Context(), "sf/code", "sebastian", 1, 100)
		do := rows[len(rows)-2].ToolCalls
		if len(do) != 1 || do[0].ID != "do-"+token[:12] || do[0].Result != refused || do[0].Status != http.StatusConflict {
			t.Fatalf("the refused press's row = %+v", do)
		}
		calls := g.calls()
		got := messages(t, calls[len(calls)-1])
		if last := got[len(got)-1]; last["role"] != "tool" || last["content"] != refused {
			t.Fatalf("the agent read %+v, want the refused press", last)
		}
		code, events, _ = chatPost(t, r, ck, s, chatPath+"/answer", url.Values{"conversation": {"1"}, "message": {strconv.FormatInt(ask, 10)}, "choice": {"top it up by 4 EUR"}})
		equal(t, "the refused attempt's replay", []any{code, events}, []any{http.StatusOK, []string{
			`note {"text":"This ask is closed: the answer “top it up by 4 EUR” came after it. If you want another answer, write it in this thread."}`, `done {}`}})
	}
	g.replies = [][]string{{call(1, "ask", bound)}}
	chatPost(t, r, ck, s, chatPath, url.Values{"message": {"offer the top-up once more"}})
	ask, token = askRow()
	infra.shas = map[string]string{"factory/projects/ai-software-factory-code.yaml": "blob3"}
	g.replies = [][]string{{say("The file moved: I read it again.")}}
	refusedPress("blob3")

	// a file that moves in the press's own gap, after its offer check
	// read it and before the writer's locked recheck, refuses the same
	// way: nothing is rebased onto the moved file and nothing written
	g.replies = [][]string{{call(1, "ask", bound)}}
	chatPost(t, r, ck, s, chatPath, url.Values{"message": {"offer the top-up once more, between the check and the write"}})
	ask, token = askRow()
	infra.mu.Lock()
	guard := len(infra.reads)
	infra.shaOnRead = func(n int) string {
		if n > guard+1 {
			return "blob4"
		}
		return ""
	}
	infra.mu.Unlock()
	g.replies = [][]string{{say("The file moved: I read it again.")}}
	refusedPress("blob4")
}

// A rung on new_card reaches the issue as a Rung line with its reason
// (roadmap 222, item 5); a rung without a reason is refused.
func TestChatNewCardRung(t *testing.T) {
	r, g := newWritesRig(t)
	instructed(t, r.chat, "sf/code", "sebastian", "new_card", "escalate")
	args := `{"title":"Cache metrics","why":"The board needs it.","summary":"It builds what the title names. A test checks it.","body":"Count hits.\n\nAcceptance:\n- The metrics work","track":"direct","track_reason":"small and clear","size":"small","rung":"frontier","rung_reason":"touches the queue"}`
	_, done, _ := proposeAndDo(t, r, g, "new_card", args)
	equal(t, "Do it", done, ran("new_card", args, "Filed sf/code#41 on track direct."))
	equal(t, "the issue's body", r.fg.issues[0]["body"], briefHead+"Count hits.\n\nAcceptance:\n- The metrics work\n\n```card\nsize: small\nrung: frontier\nrung_reason: touches the queue\n```")
	if _, _, err := r.c.doFileCard(t.Context(), actor{}, "code", factoryd.BriefText{Title: "x", Body: "y"}, 1, "direct", "", "", "", "cheap", "", "", 0, 0, 0); err == nil {
		t.Fatal("a rung without a reason was filed")
	}
}

// Close of a failed card with an issue closes the issue alone: intake ends
// the card, so CloseCard is not called.
func TestCloseAFailedCardWithAnIssue(t *testing.T) {
	r, g := newWritesRig(t)
	args := `{"task_id":"t-f"}`
	_, done, _ := proposeAndDo(t, r, g, "close", args)
	equal(t, "Do it", done, ran("close", args, "Closed #31; factoryd ends the card."))
	equal(t, "the patch", r.fg.patched, []string{`/api/v1/repos/sf/code/issues/31 {"state":"closed"}`})
	equal(t, "CloseCard", r.closed, []string(nil))
}

// A done plan's small card offers no Close. Its close, by the POST or the
// chat, hands the note to factoryd, which waives each open
// criterion and records plan_closed; the issue hears the closing words and
// closes, and the answer says what happened. A close that factoryd
// refuses closes nothing.
func TestCloseADonePlan(t *testing.T) {
	r, g := newWritesRig(t)
	r.tasks.mu.Lock()
	crit := factoryd.Plan{Round: 2, Criteria: []factoryd.PlanCriterion{{ID: "k1", Kind: factoryd.CriterionInvariant}, {ID: "k2", Kind: factoryd.CriterionInvariant}, {ID: "k3", Kind: factoryd.CriterionInvariant}},
		Cards: []factoryd.PlanCard{{Key: "int", Role: factoryd.RoleIntegration}}}
	critJSON, err := json.Marshal(crit)
	if err != nil {
		t.Fatal(err)
	}
	r.tasks.tasks = append(r.tasks.tasks,
		factoryd.BoardTask{Task: factoryd.Task{ID: "t-br", Kind: "agent", Status: "done", Track: policy.TrackPlan, Repository: "sf/code", IssueNumber: 50,
			Objective: "Build the stats."}},
		factoryd.BoardTask{Task: factoryd.Task{ID: "t-lr", Kind: "agent", Status: "done", Track: policy.TrackPlan, Repository: "sf/code", IssueNumber: 51,
			Objective: "Build the links."}},
		factoryd.BoardTask{Task: factoryd.Task{ID: "t-one", Kind: "agent", Status: "done", Track: policy.TrackPlan, Repository: "sf/code", IssueNumber: 53,
			Objective: "Build the one."}},
		factoryd.BoardTask{Task: factoryd.Task{ID: "t-cl", Kind: "agent", Status: "done", Track: policy.TrackPlan, Repository: "sf/code", IssueNumber: 54,
			Objective: "Build the closed one."}},
		factoryd.BoardTask{Task: factoryd.Task{ID: "t-fp", Kind: "agent", Status: "failed", Track: policy.TrackPlan, Repository: "sf/code", IssueNumber: 56,
			Objective: "Build the failed one."}},
		factoryd.BoardTask{Task: factoryd.Task{ID: "t-cc", Kind: "agent", Status: "closed", Track: policy.TrackPlan, Repository: "sf/code", IssueNumber: 59,
			Objective: "Build the closed one with criteria open."}},
		factoryd.BoardTask{Task: factoryd.Task{ID: "t-cc-int", Kind: "agent", Status: "merged", MergeCommit: "abc", Source: factoryd.SourcePlan, Parent: "t-cc", PlanKey: "int", Repository: "sf/code", IssueNumber: 61,
			Objective: "Integrate."}},
		factoryd.BoardTask{Task: factoryd.Task{ID: "t-fp-int", Kind: "agent", Status: "merged", MergeCommit: "abc", Source: factoryd.SourcePlan, Parent: "t-fp", PlanKey: "int", Repository: "sf/code", IssueNumber: 57,
			Objective: "Integrate."}},
		factoryd.BoardTask{Task: factoryd.Task{ID: "t-cl-int", Kind: "agent", Status: "merged", MergeCommit: "abc", Source: factoryd.SourcePlan, Parent: "t-cl", PlanKey: "int", Repository: "sf/code", IssueNumber: 58,
			Objective: "Integrate."}},
		factoryd.BoardTask{Task: factoryd.Task{ID: "t-lr-int", Kind: "agent", Status: "merged", MergeCommit: "abc", Source: factoryd.SourcePlan, Parent: "t-lr", PlanKey: "int", Repository: "sf/code", IssueNumber: 52,
			Objective: "Integrate."}},
		factoryd.BoardTask{Task: factoryd.Task{ID: "t-one-int", Kind: "agent", Status: "merged", MergeCommit: "abc", Source: factoryd.SourcePlan, Parent: "t-one", PlanKey: "int", Repository: "sf/code", IssueNumber: 55,
			Objective: "Integrate."}})
	if r.tasks.plans == nil {
		r.tasks.plans = map[string][]factoryd.PlanRevision{}
	}
	one := crit
	one.Criteria = crit.Criteria[:1]
	oneJSON, _ := json.Marshal(one)
	r.tasks.plans["t-br"] = []factoryd.PlanRevision{{TaskID: "t-br", Revision: 1, Plan: json.RawMessage(`{"round": 1, "outline": ["the console"]}`)}}
	r.tasks.plans["t-lr"] = []factoryd.PlanRevision{{TaskID: "t-lr", Revision: 1, Plan: critJSON}}
	r.tasks.plans["t-one"] = []factoryd.PlanRevision{{TaskID: "t-one", Revision: 1, Plan: oneJSON}}
	r.tasks.plans["t-fp"] = []factoryd.PlanRevision{{TaskID: "t-fp", Revision: 1, Plan: oneJSON}}
	r.tasks.plans["t-cc"] = []factoryd.PlanRevision{{TaskID: "t-cc", Revision: 1, Plan: oneJSON}}
	r.tasks.plans["t-cl"] = []factoryd.PlanRevision{{TaskID: "t-cl", Revision: 1, Plan: oneJSON}}
	r.tasks.criteria = map[string][]factoryd.CriterionVerdict{
		"t-lr-int":  {{Criterion: "k1", Verdict: "met", Source: "review", Kind: factoryd.CriterionInvariant}},
		"t-one-int": {{Criterion: "k1", Verdict: "unmet", Source: "review", Kind: factoryd.CriterionInvariant}},
		"t-fp-int":  {{Criterion: "k1", Verdict: "unmet", Source: "review", Kind: factoryd.CriterionInvariant}},
		"t-cl-int":  {{Criterion: "k1", Verdict: "unmet", Source: "review", Kind: factoryd.CriterionInvariant}},
		"t-cc-int":  {{Criterion: "k1", Verdict: "unmet", Source: "review", Kind: factoryd.CriterionInvariant}},
	}
	r.tasks.planClosed = map[string]time.Time{"t-cl": time.Now()}
	r.tasks.mu.Unlock()
	// each integration card merged at the head its criteria gate judged
	r.events.mu.Lock()
	for _, id := range []string{"t-lr-int", "t-one-int", "t-fp-int", "t-cl-int", "t-cc-int"} {
		r.events.rows = append(r.events.rows,
			factoryd.Event{TaskID: id, Kind: factoryd.EventCriteriaJudged, Detail: map[string]any{"head": "h-" + id}},
			factoryd.Event{TaskID: id, Kind: factoryd.EventPullRequestMerged, Detail: map[string]any{"by": factoryd.MergeUser, "head": "h-" + id}})
	}
	r.events.mu.Unlock()
	var closes []string
	closeErr := error(nil)
	decide := func(id, note string, approver bool) (int, error) {
		open := map[string]int{"t-lr": 2, "t-one": 1}[id]
		switch {
		case closeErr != nil:
			return 0, closeErr
		case open > 0 && !approver:
			return 0, factoryd.ErrNotApprover
		case open > 0 && strings.TrimSpace(note) == "":
			return 0, factoryd.ErrNoReason
		}
		return open, nil
	}
	r.c.cfg.CheckClosePlan = func(_ context.Context, id, _, note string, approver bool) error {
		_, err := decide(id, note, approver)
		return err
	}
	r.c.cfg.CloseHeldPlan = func(_ context.Context, id, by, note string, approver bool) (int, string, bool, error) {
		open, err := decide(id, note, approver)
		if err != nil {
			return 0, "", false, err
		}
		closes = append(closes, fmt.Sprintf("%s by %s: %d waived with %q", id, by, open, note))
		return open, factoryd.PlanCloseWords(by, note, true), true, nil
	}
	ck, s := r.loggedIn(t)
	body := r.do(httptest.NewRequest(http.MethodGet, "/?project=ai-software-factory-code", nil), ck).Body.String()
	// a done plan's small card offers no Close: the close is the chat's
	// and the POST's, with the note that waives
	for _, id := range []string{"t-br", "t-cl", "t-fp", "t-cc", "t-lr", "t-one"} {
		if face := faceOf(t, body, id); strings.Contains(face, "/close") || strings.Contains(face, "<form") {
			t.Errorf("the finished plan %s's small card offers a Close:\n%s", id, face)
		}
	}
	equal(t, "the action that fits a done plan", fitting(factoryd.Task{Status: "done", Track: policy.TrackPlan}, capFacts{}),
		"`close` with a note ends a plan that still holds production, and a new card continues the work")
	equal(t, "the same as a human reads it", factoryd.ForHuman(fitting(factoryd.Task{Status: "done", Track: policy.TrackPlan}, capFacts{})),
		"“End the card” with a note ends a plan that still holds production, and a new card continues the work")
	if strings.Contains(body, `role="alert"`) && strings.Contains(body, "the criteria of") {
		t.Errorf("the board shows a problem for a plan's criteria")
	}

	rec := r.do(post("/tasks/t-br/resolve", url.Values{"action": {factoryd.ActClose}, "csrf": {s.csrf}, "project": {"ai-software-factory-code"}}), ck)
	equal(t, "the button", rec.Code, http.StatusSeeOther)
	equal(t, "the patch", r.fg.patched, []string{`/api/v1/repos/sf/code/issues/50 {"state":"closed"}`})
	equal(t, "the closing words", r.fg.comments["/api/v1/repos/sf/code/issues/50/comments"], "closed by sebastian; its merged cards stay on main")
	equal(t, "CloseCard", r.closed, []string(nil))
	equal(t, "the plan close", closes, []string{`t-br by sebastian: 0 waived with ""`})

	closes = nil
	code, msg := refused(t, r, "close", toolInput{TaskID: "t-lr"})
	equal(t, "close without a note", []any{code, msg, closes, len(r.fg.patched)},
		[]any{http.StatusBadRequest, "Plan #51 has open criteria, and Close waives each with your note as the reason: write the note and close again.", []string(nil), 1})
	args := `{"task_id":"t-lr","note":"The cards moved to the rebuild."}`
	_, done, _ := proposeAndDo(t, r, g, "close", args)
	equal(t, "Do it", done, ran("close", args, "Closed plan #51: its open criteria are waived, and its merged cards stay on main."))
	equal(t, "the waivers", closes, []string{`t-lr by sebastian: 2 waived with "The cards moved to the rebuild."`})
	equal(t, "the closing words", r.fg.comments["/api/v1/repos/sf/code/issues/51/comments"],
		"closed by sebastian: The cards moved to the rebuild; its merged cards stay on main")
	equal(t, "the patch", r.fg.patched, []string{`/api/v1/repos/sf/code/issues/50 {"state":"closed"}`, `/api/v1/repos/sf/code/issues/51 {"state":"closed"}`})

	for _, tc := range []struct {
		name string
		err  error
		code int
		want string
	}{
		{"a note too long", factoryd.ErrNoteTooLong, http.StatusBadRequest, "The note of a plan's Close is at most 2000 bytes, as it becomes each waiver's reason: shorten it."},
		{"a plan closed already", factoryd.ErrPlanClosed, http.StatusConflict, "Plan #51 is closed already: reload the board."},
		{"a plan no longer at rest", factoryd.ErrNotDonePlan, http.StatusConflict, "Plan #51 is no longer at rest, so Close no longer fits: reload the board."},
		{"a terminal error", errors.New("plan t-lr has no integration card (type: terminal, retryable: false)"), http.StatusInternalServerError,
			"The plan could not be closed: plan t-lr has no integration card. Reload the board and press Close again, or ask an approver."},
	} {
		closeErr = tc.err
		code, msg := refused(t, r, "close", toolInput{TaskID: "t-lr", Note: "again"})
		equal(t, tc.name, []any{code, msg}, []any{tc.code, tc.want})
	}
	// the sweep's finishing step posts the words between factoryd's write
	// and the console's post: the issue carries them once
	closeErr = nil
	r.c.cfg.CheckClosePlan = func(context.Context, string, string, string, bool) error { return nil }
	const issue53 = "/api/v1/repos/sf/code/issues/53/comments"
	words := "closed by sebastian: swept first; its merged cards stay on main"
	r.c.cfg.CloseHeldPlan = func(_ context.Context, id, by, note string, _ bool) (int, string, bool, error) {
		r.fg.mu.Lock()
		r.fg.posted[issue53] = append(r.fg.posted[issue53], words)
		r.fg.mu.Unlock()
		return 1, factoryd.PlanCloseWords(by, note, true), true, nil
	}
	rec = r.do(post("/tasks/t-one/resolve", url.Values{"action": {factoryd.ActClose}, "csrf": {s.csrf}, "project": {"ai-software-factory-code"}, "close.note": {"swept first"}}), ck)
	equal(t, "the press after the sweep", rec.Code, http.StatusSeeOther)
	equal(t, "the words once", r.fg.commentBodies(issue53), []string{words})
	r.c.cfg.CloseHeldPlan = func(context.Context, string, string, string, bool) (int, string, bool, error) {
		return 0, "", false, closeErr
	}
	closeErr = leakyError()
	code, msg = refused(t, r, "close", toolInput{TaskID: "t-lr", Note: "again"})
	equal(t, "a failed waiver", code, http.StatusInternalServerError)
	maskedLeak(t, "the waiver's refusal", msg)
	equal(t, "patched after the failures", len(r.fg.patched), 3)
}

// A writer who is no approver cannot close a plan with open criteria: the
// refusal names the role and the action that fits, and nothing closes.
func TestCloseADonePlanNeedsAnApprover(t *testing.T) {
	r, _ := newWritesRig(t)
	r.ledger.approvers = []string{"alice"}
	r.tasks.mu.Lock()
	r.tasks.tasks = append(r.tasks.tasks, factoryd.BoardTask{Task: factoryd.Task{ID: "t-lr", Kind: "agent", Status: "done", Track: policy.TrackPlan,
		Repository: "sf/code", IssueNumber: 51, Objective: "Build the links."}})
	r.tasks.mu.Unlock()
	r.fg.deps = map[string][]map[string]any{"/api/v1/repos/sf/code/issues/51/dependencies": dependsOn(7)}
	var approvers []bool
	r.c.cfg.CheckClosePlan = func(_ context.Context, _, _, _ string, approver bool) error {
		approvers = append(approvers, approver)
		return factoryd.ErrNotApprover
	}
	r.c.cfg.CloseHeldPlan = func(context.Context, string, string, string, bool) (int, string, bool, error) {
		t.Error("a refused Close reached the write")
		return 0, "", false, nil
	}
	code, msg := refused(t, r, "close", toolInput{TaskID: "t-lr", Note: "done with it"})
	equal(t, "a writer's close", []any{code, msg, approvers, len(r.fg.patched)}, []any{http.StatusForbidden,
		"Only the approvers of project ai-software-factory-code may close plan #51 while it has open criteria, because Close waives each of them: ask an approver to close it.", []bool{false}, 0})
	equal(t, "a refused Close writes nothing, its dependencies stay", writesOf(r.fg), []string(nil))
}

// The answer to a plan's Close says its merged cards stay on main only when
// the plan holds a merge.
func TestClosePlanAnswerNamesMergedCardsOnlyWhenThereAreSome(t *testing.T) {
	r, g := newWritesRig(t)
	r.tasks.mu.Lock()
	r.tasks.tasks = append(r.tasks.tasks,
		factoryd.BoardTask{Task: factoryd.Task{ID: "t-nm", Kind: "agent", Status: "failed", Track: policy.TrackPlan, Repository: "sf/code", IssueNumber: 70, Objective: "Never merged."}},
		factoryd.BoardTask{Task: factoryd.Task{ID: "t-mm", Kind: "agent", Status: "done", Track: policy.TrackPlan, Repository: "sf/code", IssueNumber: 71, Objective: "Merged."}},
		factoryd.BoardTask{Task: factoryd.Task{ID: "t-mm-card", Kind: "agent", Status: "done", MergeCommit: "abc", Source: factoryd.SourcePlan, Parent: "t-mm", PlanKey: "a", Repository: "sf/code", IssueNumber: 72, Objective: "A card."}})
	r.tasks.mu.Unlock()
	r.c.cfg.CheckClosePlan = func(context.Context, string, string, string, bool) error { return nil }
	r.c.cfg.CloseHeldPlan = func(_ context.Context, id, by, note string, _ bool) (int, string, bool, error) {
		return 0, factoryd.PlanCloseWords(by, note, id == "t-mm"), id == "t-mm", nil
	}
	for id, want := range map[string]string{"t-nm": "Closed plan #70.", "t-mm": "Closed plan #71: its merged cards stay on main."} {
		args := `{"task_id":"` + id + `"}`
		_, done, _ := proposeAndDo(t, r, g, "close", args)
		equal(t, id, done, ran("close", args, want))
	}
}

// No small card offers Close, a press the opened card carries; the answer
// form of a card at its session cap says what the answer does, and its
// answer is a grant: one session_granted row via button. A stopped card's
// opened card answers from its case, the words riding the note.
func TestCardFaceCloseAndGrant(t *testing.T) {
	r, _ := newWritesRig(t)
	ck, s := r.loggedIn(t)
	seatAsk(r, "t-cap", factoryd.CaseSessionCap, roomyFacts(nil))
	seatAsk(r, "t-e", factoryd.CaseOther, roomyFacts(nil))
	body := r.do(httptest.NewRequest(http.MethodGet, "/?project=ai-software-factory-code", nil), ck).Body.String()
	for _, id := range []string{"t-plan", "t-e", "t-cap", "t-a", "t-r", "t-done", "t-f"} {
		if face := faceOf(t, body, id); strings.Contains(face, "/close") || strings.Contains(face, `value="close"`) {
			t.Errorf("the small card of %s offers Close:\n%s", id, face)
		}
	}
	if extend := answerForm(t, drawer(t, r, ck, "t-cap", "overview"), factoryd.ActExtend); extend.Action != "/tasks/t-cap/resolve" || extend.Label != "Give more room" {
		t.Errorf("the capped card's answer = %+v, want it to extend", extend)
	}
	if note := answerForm(t, drawer(t, r, ck, "t-e", "overview"), factoryd.ActNote); note.Action != "/tasks/t-e/resolve" || note.Label != "Not now" || !note.Values.Has("note.note") {
		t.Errorf("the question's answer = %+v, want its case's Not now with the note for the words", note)
	}
	before := r.events.count()
	rec := r.do(post("/tasks/t-cap/answer", url.Values{"csrf": {s.csrf}, "answer": {"Trim to 1 MB first."}}), ck)
	equal(t, "the grant", rec.Code, http.StatusSeeOther)
	equal(t, "the comment", r.fg.comments["/api/v1/repos/sf/code/issues/14/comments"], "Trim to 1 MB first.")
	checkRows(t, r.events, before, wantRow{kind: factoryd.EventSessionGranted, repo: "sf/code", taskID: "t-cap",
		detail: map[string]any{"action": factoryd.ActExtend, "case_id": int64(1), "answer": "Trim to 1 MB first.", "comment": int64(1)}})
}

// A card without an issue closes through factoryd's CloseCard alone
// (roadmap 170), by the chat and the close POST, each close answer
// recorded first: one card_closed row each, no Forgejo call.
func TestCloseACardWithoutAnIssue(t *testing.T) {
	r, g := newWritesRig(t)
	r.tasks.mu.Lock()
	r.tasks.tasks = append(r.tasks.tasks,
		factoryd.BoardTask{Task: factoryd.Task{ID: "t-n", Kind: "agent", Status: "queued", Track: policy.TrackDirect, Repository: "sf/code", Objective: "Tidy the docs."}},
		factoryd.BoardTask{Task: factoryd.Task{ID: "t-nf", Kind: "agent", Status: "failed", Repository: "sf/code", Objective: "Write it up."}})
	r.tasks.mu.Unlock()
	before := r.events.count()
	args := `{"task_id":"t-n"}`
	_, done, _ := proposeAndDo(t, r, g, "close", args)
	equal(t, "Do it", done, ran("close", args, "Closed card t-n."))
	chatRows(t, r.events, before, "sebastian",
		factoryd.Event{Repository: "sf/code", TaskID: "t-n", Kind: factoryd.EventCardClosed, Detail: map[string]any{"note": ""}})

	ck, s := r.loggedIn(t)
	before = r.events.count()
	rec := r.do(post("/tasks/t-nf/resolve", url.Values{"action": {factoryd.ActClose}, "close.note": {"Moved to the local plan."},
		"csrf": {s.csrf}, "project": {"ai-software-factory-code"}}), ck)
	equal(t, "the button", rec.Code, http.StatusSeeOther)
	checkRows(t, r.events, before, wantRow{kind: factoryd.EventCardClosed, repo: "sf/code", taskID: "t-nf", detail: map[string]any{"note": "Moved to the local plan."}})
	equal(t, "the close answers", r.closeAnswers, []string{`t-n by sebastian "" after []`, `t-nf by sebastian "Moved to the local plan." after []`})
	equal(t, "CloseCard", r.closed, []string{"t-n by sebastian", "t-nf by sebastian"})
	equal(t, "Forgejo", writesOf(r.fg), []string(nil))
}

// A card without an issue waiting on a human (a report task after six
// provider refusals) offers no answer, which has no issue to go on: Close
// ends it, and the answer's refusal is the real Act's.
func TestAWaitingCardWithoutAnIssueOffersClose(t *testing.T) {
	r, _ := newWritesRig(t)
	r.tasks.mu.Lock()
	r.tasks.tasks = append(r.tasks.tasks,
		factoryd.BoardTask{Task: factoryd.Task{ID: "t-nw", Kind: "agent", Status: "waiting-human", Repository: "sf/code",
			Objective: "Write it up."}, Escalation: "the model provider refused the first call of 6 sessions in a row (status 429): busy"},
		factoryd.BoardTask{Task: factoryd.Task{ID: "t-nf", Kind: "agent", Status: "failed", Repository: "sf/code", Objective: "Write it up."}})
	r.tasks.mu.Unlock()
	ck, _ := r.loggedIn(t)
	if esc := escalationOf(t, r, ck, "t-nw"); strings.Contains(esc, `action="/tasks/t-nw/answer"`) || !strings.Contains(esc, `name="action" value="close"`) {
		t.Errorf("the waiting card without an issue =\n%s\nwant Close and no answer form", esc)
	}
	ra := newRealRunner(t, policy.AutonomyManual)
	ra.seed(t, factoryd.Task{ID: "t-nw", Kind: "agent", Status: "waiting-human", Track: policy.TrackDirect, BudgetEUR: 5, Objective: "Write it up."})
	ra.seed(t, factoryd.Task{ID: "t-nf", Kind: "agent", Status: "failed", Track: policy.TrackDirect, BudgetEUR: 5, Objective: "Write it up."})
	ra.wire(r, "t-nw", false)
	// a waiting card with no case waits on the heal pass; the failed card
	// meets the real Act's gate, which names a card with no issue by its
	// title, and the chat's door adds the task id its tools take
	for id, want := range map[string]string{"t-nw": "this card waits with no open ask: the factory opens one within a minute",
		"t-nf": "no ask is open on card “Write it up.” (t-nf), so `continue` has nothing to answer, and the human may take `replan` and `close`"} {
		code, msg := refused(t, r, "answer", toolInput{TaskID: id, Text: "go on"})
		equal(t, "answer "+id, []any{code, msg}, []any{http.StatusConflict, want})
	}
}

// A write on a card of a project without agents, such as an answer on
// the infra project's human card, is judged by Forgejo's writers of its
// repository, as on any project: the console's writer lists name only the
// agents' projects and the factory's own.
func TestWritesOnAProjectWithoutAgents(t *testing.T) {
	r, _ := newWritesRig(t)
	r.c.cfg.Writers = func(context.Context) (string, map[string][]string, error) {
		return "sf/code", map[string][]string{"sf/code": {"sebastian"}}, nil
	}
	r.repoWriters["sf/infra"] = []string{"sebastian"}
	r.forgetWriters()
	r.tasks.mu.Lock()
	r.tasks.tasks = append(r.tasks.tasks, factoryd.BoardTask{Task: factoryd.Task{ID: "t-h", Kind: "human", Status: "waiting-human",
		Repository: "sf/infra", IssueNumber: 5, Objective: "The configuration was rejected."}})
	r.tasks.mu.Unlock()
	ck, s := r.loggedIn(t)
	answer := func() int {
		return r.do(post("/tasks/t-h/answer", url.Values{"csrf": {s.csrf}, "answer": {"fixed in infra"}, "project": {"ai-software-factory-infra"}}), ck).Code
	}
	equal(t, "answer on sf/infra", answer(), http.StatusSeeOther)
	equal(t, "the comment", r.fg.comments["/api/v1/repos/sf/infra/issues/5/comments"], "fixed in infra")
	r.repoWriters["sf/infra"] = nil
	r.forgetWriters()
	equal(t, "answer by a non-writer of sf/infra", answer(), http.StatusForbidden)
}

func dependsOn(numbers ...int64) []map[string]any {
	var out []map[string]any
	for _, n := range numbers {
		out = append(out, map[string]any{"number": n, "state": "open", "repository": map[string]any{"owner": "sf", "name": "code"}})
	}
	return out
}

const depsPath = "/api/v1/repos/sf/code/issues/31/dependencies"

// Close removes the issues the card's issue depends on, which Forgejo
// refuses to close it over (412 while one is open), then closes it; the
// note names them. #31 depends on #7 and #9, so the note is the human's
// words, a blank line, and "It no longer waits on #7 and #9.".
func TestCloseRemovesTheCardsOwnDependencies(t *testing.T) {
	r, _ := newWritesRig(t)
	r.fg.deps = map[string][]map[string]any{depsPath: dependsOn(7, 9)}
	ck, s := r.loggedIn(t)
	rec := r.do(post("/tasks/t-f/resolve", url.Values{"action": {factoryd.ActClose}, "csrf": {s.csrf}, "close.note": {"Not needed."}, "project": {"ai-software-factory-code"}}), ck)
	equal(t, "the button", rec.Code, http.StatusSeeOther)
	equal(t, "the removals", r.fg.deleted, []string{depsPath + " 7", depsPath + " 9"})
	equal(t, "the note", r.fg.comments["/api/v1/repos/sf/code/issues/31/comments"], "Not needed.\n\nIt no longer waits on #7 and #9.")
	equal(t, "the patch", r.fg.patched, []string{`/api/v1/repos/sf/code/issues/31 {"state":"closed"}`})
	equal(t, "the order", writesOf(r.fg), []string{"DELETE " + depsPath, "DELETE " + depsPath, "POST /api/v1/repos/sf/code/issues/31/comments", "PATCH /api/v1/repos/sf/code/issues/31"})
}

// One dependency, no note: the sentence alone, "It no longer waits on #7.".
func TestCloseNamesASingleDependency(t *testing.T) {
	r, _ := newWritesRig(t)
	r.fg.deps = map[string][]map[string]any{depsPath: dependsOn(7)}
	ck, s := r.loggedIn(t)
	r.do(post("/tasks/t-f/resolve", url.Values{"action": {factoryd.ActClose}, "csrf": {s.csrf}, "project": {"ai-software-factory-code"}}), ck)
	equal(t, "the note", r.fg.comments["/api/v1/repos/sf/code/issues/31/comments"], "It no longer waits on #7.")
}

// A failed removal refuses the close with Forgejo's reason, scrubbed, and
// closes nothing.
func TestCloseRefusedWhenARemovalFails(t *testing.T) {
	r, _ := newWritesRig(t)
	r.fg.deps = map[string][]map[string]any{depsPath: dependsOn(7)}
	r.fg.failDeps = "no push to https://user:pass@git.example/x with Authorization: Bearer abcdef0123456789"
	ck, s := r.loggedIn(t)
	rec := r.do(post("/tasks/t-f/resolve", url.Values{"action": {factoryd.ActClose}, "csrf": {s.csrf}, "project": {"ai-software-factory-code"}}), ck)
	equal(t, "the status", rec.Code, http.StatusBadGateway)
	for _, leak := range []string{"user:pass", "abcdef0123456789"} {
		if strings.Contains(rec.Body.String(), leak) {
			t.Errorf("the refusal %q leaks %q", rec.Body, leak)
		}
	}
	if !strings.HasPrefix(rec.Body.String(), "Forgejo refused to remove #31's dependency on sf/code#7: ") {
		t.Errorf("the refusal = %q", rec.Body)
	}
	equal(t, "the writes", writesOf(r.fg), []string{"DELETE " + depsPath})
}

// A removal Forgejo refuses for good (a 404 permission check) names the edge
// and the fitting action, not "try again".
func TestCloseRefusedForGoodNamesTheEdge(t *testing.T) {
	r, _ := newWritesRig(t)
	r.fg.deps = map[string][]map[string]any{depsPath: dependsOn(7)}
	r.fg.failDeps, r.fg.depsStatus = "not found", http.StatusNotFound
	ck, s := r.loggedIn(t)
	rec := r.do(post("/tasks/t-f/resolve", url.Values{"action": {factoryd.ActClose}, "csrf": {s.csrf}, "project": {"ai-software-factory-code"}}), ck)
	equal(t, "the refusal", []any{rec.Code, strings.TrimSpace(rec.Body.String())}, []any{http.StatusBadGateway,
		"Forgejo refused to remove #31's dependency on sf/code#7: not found. Remove that dependency in Forgejo, then press Close again."})
	equal(t, "the patches", r.fg.patched, []string(nil))
}

// An edge Forgejo keeps despite the removal leaves its 412 on the close:
// the refusal carries Forgejo's own reason, and the close answer recorded
// ahead of the close is deleted, so no later close reads it.
func TestCloseRefusalNamesForgejosReason(t *testing.T) {
	r, _ := newWritesRig(t)
	r.fg.deps = map[string][]map[string]any{depsPath: dependsOn(7)}
	r.fg.depsStay = true
	ck, s := r.loggedIn(t)
	rec := r.do(post("/tasks/t-f/resolve", url.Values{"action": {factoryd.ActClose}, "csrf": {s.csrf}, "project": {"ai-software-factory-code"}}), ck)
	equal(t, "the refusal", []any{rec.Code, strings.TrimSpace(rec.Body.String())}, []any{http.StatusBadGateway,
		"Forgejo refused to close the issue: cannot close this issue because it still has open dependencies. Try again in a moment."})
	equal(t, "the close answers", len(r.closeAnswers), 1)
	equal(t, "the dropped close answers", r.dropped, []int64{1})
}

// A plan's Close takes the plan issue's own dependencies off first, as any
// Close does, because Forgejo refuses to close over them: a removal that
// fails refuses before factoryd writes anything; otherwise the words come
// first, then the sentence naming the removed edges, then the close.
func TestClosePlanRemovesItsOwnDependencies(t *testing.T) {
	r, _ := newWritesRig(t)
	const plan = "/api/v1/repos/sf/code/issues/60/dependencies"
	r.tasks.mu.Lock()
	r.tasks.tasks = append(r.tasks.tasks, factoryd.BoardTask{Task: factoryd.Task{ID: "t-dep", Kind: "agent", Status: "failed", Track: policy.TrackPlan,
		Repository: "sf/code", IssueNumber: 60, Objective: "Build the dependent."}},
		factoryd.BoardTask{Task: factoryd.Task{ID: "t-shut", Kind: "agent", Status: "closed", Track: policy.TrackPlan,
			Repository: "sf/code", IssueNumber: 62, Objective: "Already closed."}})
	r.tasks.mu.Unlock()
	var closes int
	r.c.cfg.CheckClosePlan = func(context.Context, string, string, string, bool) error { return nil }
	r.c.cfg.CloseHeldPlan = func(_ context.Context, _, by, note string, _ bool) (int, string, bool, error) {
		closes++
		return 0, factoryd.PlanCloseWords(by, note, false), false, nil
	}
	r.fg.deps = map[string][]map[string]any{plan: dependsOn(7)}
	r.fg.failDeps = "no push"
	ck, s := r.loggedIn(t)
	rec := r.do(post("/tasks/t-dep/resolve", url.Values{"action": {factoryd.ActClose}, "csrf": {s.csrf}, "project": {"ai-software-factory-code"}}), ck)
	equal(t, "a refused removal", []any{rec.Code, closes}, []any{http.StatusBadGateway, 0})
	r.fg.failDeps = ""
	rec = r.do(post("/tasks/t-dep/resolve", url.Values{"action": {factoryd.ActClose}, "csrf": {s.csrf}, "project": {"ai-software-factory-code"}}), ck)
	equal(t, "the button", rec.Code, http.StatusSeeOther)
	equal(t, "the order", writesOf(r.fg), []string{"DELETE " + plan, "DELETE " + plan, "POST /api/v1/repos/sf/code/issues/60/comments",
		"POST /api/v1/repos/sf/code/issues/60/comments", "PATCH /api/v1/repos/sf/code/issues/60"})
	equal(t, "the comments", r.fg.commentBodies("/api/v1/repos/sf/code/issues/60/comments"),
		[]string{"closed by sebastian", "It no longer waits on #7."})
	equal(t, "closes", closes, 1)

	// a closed plan's issue is closed already: its dependencies stay
	r.fg.deleted = nil
	r.fg.deps = map[string][]map[string]any{"/api/v1/repos/sf/code/issues/62/dependencies": dependsOn(7)}
	r.do(post("/tasks/t-shut/resolve", url.Values{"action": {factoryd.ActClose}, "csrf": {s.csrf}, "project": {"ai-software-factory-code"}}), ck)
	// (the fake refuses the PATCH over an open dependency whatever the issue's
	// state; only the removal is under test)
	equal(t, "the removals on a closed plan", r.fg.deleted, []string(nil))
}

// By hand: the agent's close in a human's turn goes out as its decider,
// factory-chat: the dependency's removal, the note and the close each carry
// the project agent's token.
func TestTheAgentsCloseGoesOutAsTheChatBot(t *testing.T) {
	r, _ := newWritesRig(t)
	r.fg.deps = map[string][]map[string]any{depsPath: dependsOn(7)}
	_, s := r.loggedIn(t)
	r.fg.calls = nil
	a := actor{s: s, repository: "sf/code", via: factoryd.ViaChat, decider: "agent"}
	if _, err := r.c.doClose(t.Context(), a, "t-f", "Not needed."); err != nil {
		t.Fatal(err)
	}
	writes := slices.DeleteFunc(slices.Clone(r.fg.calls), func(s string) bool { return strings.HasPrefix(s, "GET ") })
	equal(t, "the writes", writes, []string{"DELETE " + depsPath + " Bearer chat-token",
		"POST /api/v1/repos/sf/code/issues/31/comments Bearer chat-token", "PATCH /api/v1/repos/sf/code/issues/31 Bearer chat-token"})
}
