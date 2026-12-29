package console

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// newWritesRig is the chat rig with the cards the writes need beside #5,
// #11 and #13: #14 t-cap waiting at its session cap (three sessions of
// the policy's three), #7 t-done done, #31 t-f failed, and #21 t-a and
// #22 t-b in the backlog of process spec, which has the dependencies
// block. #21, #22 and #5 t-m are cards of plan t-pl; withPlan adds it.
func newWritesRig(t *testing.T) (*rig, *chatGateway) {
	r, _, g := newChatRig(t)
	r.cards(t,
		cardfaces.BoardTask{Task: kernel.Task{ID: "t-pl", Kind: "agent", Status: "done", Track: policy.TrackPlan, Process: "spec",
			Repository: "sf/code", IssueNumber: 30, Objective: "Plan the links."}},
		cardfaces.BoardTask{Task: kernel.Task{ID: "t-cap", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 14,
			Objective: "Trim the logs.", Usage: kernel.TaskUsage{Attempts: 3}}, AskKind: casekinds.CaseSessionCap,
			Escalation: "the session cap is reached: every finding sent to the agent so far goes to a human\nlast: the checks failed"},
		cardfaces.BoardTask{Task: kernel.Task{ID: "t-done", Kind: "agent", Status: "done", Repository: "sf/code", IssueNumber: 7,
			Objective: "Add the schema."}},
		cardfaces.BoardTask{Task: kernel.Task{ID: "t-f", Kind: "agent", Status: "failed", Repository: "sf/code", IssueNumber: 31,
			Objective: "Add the cache."}},
		cardfaces.BoardTask{Task: kernel.Task{ID: "t-a", Kind: "agent", Status: "queued", Track: policy.TrackDirect, Process: "spec",
			Repository: "sf/code", IssueNumber: 21, Objective: "Add the API.", Source: kernel.SourcePlan, Parent: "t-pl"}},
		cardfaces.BoardTask{Task: kernel.Task{ID: "t-b", Kind: "agent", Status: "queued", Track: policy.TrackDirect, Process: "spec",
			Repository: "sf/code", IssueNumber: 22, Objective: "Add the web UI.", Source: kernel.SourcePlan, Parent: "t-pl"}},
		cardfaces.BoardTask{Task: kernel.Task{ID: "t-plan", Kind: "agent", Status: "waiting-human", Track: policy.TrackPlan, Process: "spec",
			Repository: "sf/code", IssueNumber: 40, Objective: "Plan the shortener."}})
	r.patch(t, "t-m", `source = $2, parent_task = $3`, kernel.SourcePlan, "t-pl")
	return r, g
}

// withPlan adds plan #30 t-pl, whose cards are also #31 t-k1 and #32
// t-k2, and #33 t-d, a direct card of no plan. They sit apart from the
// rig so the queue holds no more cards than the cards it already counts.
func withPlan(t testing.TB, r *rig) {
	t.Helper()
	if _, ok, err := r.pg.Task(t.Context(), "t-pl"); err != nil {
		t.Fatal(err)
	} else if ok {
		r.patch(t, "t-pl", `status = 'waiting-human', finished_at = NULL`)
	} else {
		r.cards(t, cardfaces.BoardTask{Task: kernel.Task{ID: "t-pl", Kind: "agent", Status: "waiting-human", Track: policy.TrackPlan, Process: "spec",
			Repository: "sf/code", IssueNumber: 30, Objective: "Plan the links."}})
	}
	r.cards(t,
		cardfaces.BoardTask{Task: kernel.Task{ID: "t-k1", Kind: "agent", Status: "queued", Track: policy.TrackDirect, Process: "spec",
			Repository: "sf/code", IssueNumber: 31, Objective: "Add the first link.", Source: kernel.SourcePlan, Parent: "t-pl"}},
		cardfaces.BoardTask{Task: kernel.Task{ID: "t-k2", Kind: "agent", Status: "queued", Track: policy.TrackDirect, Process: "spec",
			Repository: "sf/code", IssueNumber: 32, Objective: "Add the second link.", Source: kernel.SourcePlan, Parent: "t-pl"}},
		cardfaces.BoardTask{Task: kernel.Task{ID: "t-d", Kind: "agent", Status: "queued", Track: policy.TrackDirect, Process: "spec",
			Repository: "sf/code", IssueNumber: 33, Objective: "Add the lone card."}},
		cardfaces.BoardTask{Task: kernel.Task{ID: "t-d2", Kind: "agent", Status: "queued", Track: policy.TrackDirect, Process: "spec",
			Repository: "sf/code", IssueNumber: 34, Objective: "Add the other lone card."}})
}

// proposeAndDo has the agent call tool with args, which proposes, and the
// human press Do it: it answers the proposal's stream, the Do it's and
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
	return []string{`tool {"arguments":` + jsonbOrder(args) + `,"duration_ms":0,"name":"` + tool + `","result":"` + result + `"}`,
		`applied {"result":"` + result + `","tool":"` + tool + `"}`, `done {}`}
}

// jsonbOrder is compact JSON text v with its objects' keys in the order
// Postgres jsonb stores them: the shorter key first, equal lengths bytewise.
func jsonbOrder(v string) string {
	var walk func(any) string
	walk = func(x any) string {
		switch x := x.(type) {
		case map[string]any:
			keys := slices.SortedFunc(maps.Keys(x), func(a, b string) int { return cmp.Or(cmp.Compare(len(a), len(b)), cmp.Compare(a, b)) })
			parts := make([]string, len(keys))
			for i, k := range keys {
				kb, _ := json.Marshal(k)
				parts[i] = string(kb) + ":" + walk(x[k])
			}
			return "{" + strings.Join(parts, ",") + "}"
		case []any:
			parts := make([]string, len(x))
			for i, e := range x {
				parts[i] = walk(e)
			}
			return "[" + strings.Join(parts, ",") + "]"
		}
		b, _ := json.Marshal(x)
		return string(b)
	}
	var x any
	if err := json.Unmarshal([]byte(v), &x); err != nil {
		panic(err)
	}
	return walk(x)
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

// Close proposes, and Do it comments the note, records the close answer and closes the issue as the
// human. A final card refuses with its state. The face's Close button runs the same action.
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
		kernel.Event{Repository: "sf/code", TaskID: "t-m", IssueNumber: 5, Kind: kernel.EventCardClosed, Detail: map[string]any{"note": "Superseded by #7."}})

	code, msg := refused(t, r, "close", toolInput{TaskID: "t-done"})
	equal(t, "close of a done card", []any{code, msg},
		[]any{http.StatusConflict, "Card #7 is done, so there is nothing to close: a new card continues the work."})

	ck, s := r.loggedIn(t)
	before = r.events.count()
	rec := r.do(post("/tasks/t-m/resolve", url.Values{"action": {cases.ActClose}, "csrf": {s.csrf}, "project": {"ai-software-factory-code"}}), ck)
	equal(t, "the button", []any{rec.Code, rec.Header().Get("Location")}, []any{http.StatusSeeOther, "/?project=ai-software-factory-code"})
	checkRows(t, r.events, before, wantRow{kind: kernel.EventCardClosed, repo: "sf/code", taskID: "t-m", detail: map[string]any{"note": ""}})
	equal(t, "the button's patch", r.fg.patched[1:], []string{`/api/v1/repos/sf/code/issues/5 {"state":"closed"}`})
}

// Closing a merged card sends no webhook, so Close ends it through CloseCard as the human. The note
// is commented on the issue first and the issue stays as it is.
// A timer's note over its bound is refused with the length it has and the
// words past the bound, so the agent cuts it once instead of guessing.
func TestATimerNoteOverItsBoundIsRefusedWithItsLength(t *testing.T) {
	r, _ := newWritesRig(t)
	code, msg := refused(t, r, "set_timer", toolInput{Minutes: 15, Note: strings.Repeat("é", 200) + " past the bound", WaitsFor: "time"})
	equal(t, "a 215-character note", []any{code, msg},
		[]any{http.StatusBadRequest, `The note is 215 characters; a note holds 1 to 200: cut 15, as " past the bound" runs past it.`})
	code, msg = refused(t, r, "set_timer", toolInput{Minutes: 15, WaitsFor: "time"})
	equal(t, "an empty note", []any{code, msg},
		[]any{http.StatusBadRequest, "The note is 0 characters; a note holds 1 to 200."})
}

// A done plan moves again until it closes, so a timer that names it is set;
// once its plan_closed row stands it is refused as any ended card is.
func TestATimerNamesADonePlanUntilItCloses(t *testing.T) {
	r, _ := newWritesRig(t)
	_, s := r.loggedIn(t)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, s))
	tool, _ := r.c.chatTool("set_timer")
	in := toolInput{TaskID: "t-pl", Minutes: 5, Note: "Read the plan.", WaitsFor: "time"}
	said, _, err := runWriteOn(tool, &turn{c: r.c, r: req, a: actor{s: s, repository: "sf/code", via: kernel.ViaChat}, owner: "sebastian", conv: 1,
		p: kernel.Project{Name: "ai-software-factory-code", Repository: "sf/code"}}, in)
	if want := `Timer set, 5 minutes from now: Read the plan. It ends with #30 t-pl "Plan the links.".`; err != nil || said != want {
		t.Fatalf("the timer on a done plan: %q, %v; want %q", said, err, want)
	}
	r.sql(t, `INSERT INTO events (repository, task_id, issue_number, kind, actor, via, detail) VALUES ('sf/code', 't-pl', 30, $1, 'factory', 'factoryd', '{}')`,
		nil, kernel.EventPlanClosed)
	code, msg := refused(t, r, "set_timer", in)
	equal(t, "a timer on a closed plan", []any{code, msg},
		[]any{http.StatusConflict, "Card #30 is done, so it moves no more and wakes no thread. Read it with `card`, or name a card that has not ended."})
}

func TestClosingAMergedCard(t *testing.T) {
	r, g := newWritesRig(t)
	r.cards(t, cardfaces.BoardTask{Task: kernel.Task{ID: "t-mg", Kind: "agent", Status: "merged", Repository: "sf/code",
		IssueNumber: 9, PRNumber: 19, Objective: "Add the feed."}})
	before := r.events.count()
	args := `{"task_id":"t-mg","note":"The chain cannot carry it."}`
	_, done, _ := proposeAndDo(t, r, g, "close", args)
	equal(t, "Do it", done, ran("close", args, "Closed #9."))
	equal(t, "closed", r.closed, []string{"t-mg by sebastian"})
	equal(t, "Forgejo", writesOf(r.fg), []string{"POST /api/v1/repos/sf/code/issues/9/comments"})
	equal(t, "the note", r.fg.comments["/api/v1/repos/sf/code/issues/9/comments"], "The chain cannot carry it.")
	chatRows(t, r.events, before, "sebastian",
		kernel.Event{Repository: "sf/code", TaskID: "t-mg", IssueNumber: 9, Kind: kernel.EventCardClosed, Detail: map[string]any{"note": "The chain cannot carry it."}})

	ck, s := r.loggedIn(t)
	before = r.events.count()
	rec := r.do(post("/tasks/t-mg/resolve", url.Values{"action": {cases.ActClose}, "csrf": {s.csrf}, "project": {"ai-software-factory-code"}}), ck)
	equal(t, "the button", []any{rec.Code, rec.Header().Get("Location")}, []any{http.StatusSeeOther, "/?project=ai-software-factory-code"})
	equal(t, "closed by the button", r.closed, []string{"t-mg by sebastian", "t-mg by sebastian"})
	equal(t, "the patches", r.fg.patched, []string(nil))
	checkRows(t, r.events, before, wantRow{kind: kernel.EventCardClosed, repo: "sf/code", taskID: "t-mg", detail: map[string]any{"note": ""}})
}

// new_card files nothing without a track or a reason, and both the proposal and the run refuse such
// a call. A plan track on a process that has none is the project's refusal.
func TestChatNewCardNeedsATrackAndItsReason(t *testing.T) {
	r, g := newWritesRig(t)
	instructed(t, r.pg, "sf/code", "sebastian", "new_card", "escalate")
	// the run refuses, and the chat's call keeps the card (keptRefusal)
	runNoTrack, runNoReason := "track: direct builds at once, plan plans first, human is a person's card.", "Pass `track_reason`: one line on why the card runs on track direct."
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

// set_autonomy without a queue cap keeps the project's cap, and its proposal names it. With a cap
// it names the new one. Each proposal carries the level and cap it was offered on.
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

// poolReload lands EUR e as the loaded policy's pool.
func poolChatReload(r *rig, e float64) {
	r.c.cfg.PolicyReload = func(context.Context) error {
		r.ledger.files["ai-software-factory-code"].Escalation.Pool.EUR = e
		return nil
	}
}

// bindFailChat fails the current-conversation read of the Chat it wraps,
// so a press whose proposal holds no thread answers the read's refusal.
type bindFailChat struct{ Chat }

func (bindFailChat) CurrentConversation(context.Context, string, string) (int64, error) {
	return 0, errors.New("the store is down")
}

// A pool change is always a proposal, even in full auto or with a custom confirm list. Wrong
// corrections and a press after the approver lost the role are refused and write nothing, and
// the row's actor comes from the session. Whose press and how long a proposal lives are every
// proposal's (TestChatProposalIsTheMembersOnce).
func TestPoolProposalAccess(t *testing.T) {
	r, g, infra := poolChatRig(t, 10, 3)
	members(r)
	r.ledger.files["ai-software-factory-code"] = policy.ProjectConfig{Repository: "sf/code", MergeRule: policy.MergeAuto,
		Autonomy: policy.AutonomyAutonomous, Budget: &policy.ProjectBudget{MonthEUR: 10}, Escalation: &policy.Escalation{Pool: policy.Draw{EUR: 10}}}
	poolChatReload(r, 11)
	setArgs := `{"action":"set","eur":10,"reason":"the findings cost money"}`

	// at full auto the call still proposes; nothing runs
	ck, s := memberLogin(t, r, "alice")
	g.replies = [][]string{{fetchCall(1, "set_pool", setArgs)}}
	_, events, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"a pool for the findings"}})
	equal(t, "the proposal at full auto", events, []string{
		schemaEvent(t, r, "ai-software-factory-code", "set_pool"),
		`proposal {"arguments":` + setArgs + `,"description":"Set the pool, the pool stands at 10.00 EUR, set it at 10.00 EUR, reason the findings cost money, it would stand at 10.00 EUR",` +
			`"expires":"EXPIRES","id":"TOKEN","pool":{"action":"set","eur":10,"from_eur":10,"to_eur":10,"reason":"the findings cost money"},` +
			`"tool":"set_pool"}`,
		`done {}`})

	// a custom confirm list that leaves set_pool out proposes it too: the
	// human alone decides the pool's money
	req := httptest.NewRequest(http.MethodPost, chatPath, nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, s))
	custom := &turn{c: r.c, r: req, a: actor{s: s, repository: "sf/code", via: kernel.ViaChat}, owner: "alice",
		p: kernel.Project{Name: "ai-software-factory-code", Repository: "sf/code"}, cfg: policy.ChatConfig{Confirm: []string{}}}
	custom.stream(func(string) error { return nil }, nil)
	fetchIn(t, custom, "set_pool")
	result, customToken, customCode := custom.call(factoryd.OperatorCall{ID: "call_1", Name: "set_pool", Arguments: setArgs})
	if customToken == "" || customCode != 0 || result != "Proposed to alice: Set the pool, the pool stands at 10.00 EUR, set it at 10.00 EUR, reason the findings cost money, it would stand at 10.00 EUR. Nothing runs until they press Do it." {
		t.Fatalf("a custom confirm list that omits set_pool: %q %q %d", result, customToken, customCode)
	}

	// a wrong correction is 400 with its exact words and leaves the
	// proposal usable
	g.replies = [][]string{{call(1, "set_pool", setArgs)}}
	_, _, tokens := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"a pool once more"}})
	wrong := []struct {
		body string
		want string
	}{
		{`{"correction":{"eur":"12"}}`, `The correction is one JSON object {"correction":{"eur":12}} and nothing else.`},
		{`{"correction":{"eur":12,"actor":"eve"}}`, `The correction is one JSON object {"correction":{"eur":12}} and nothing else.`},
		{`{"correction":{"eur":12,"eur":13}}`, `The correction is one JSON object {"correction":{"eur":12}} and nothing else.`},
		{`{"correction":{"eur":12}} trailing`, `The correction is one JSON object {"correction":{"eur":12}} and nothing else.`},
		{`{"correction":{"eur":1e999}}`, "a pool change's amount is a finite number in EUR"},
		{`{"correction":{"eur":12.005}}`, "a pool change's amount is whole cents"},
		{`{"correction":{"eur":-3}}`, "Give an amount above 0 EUR for a set. A pool of 0 uses the policy's figure."},
		{`{"correction":{"eur":900000000001}}`, "a pool change's amount is too large"},
		{strings.Repeat(" ", 8<<10) + `{"correction":{"eur":12}}`, "The correction's body is over 8192 bytes. Press the proposal again."},
	}
	for _, w := range wrong {
		if code, body, _ := chatPostRaw(t, r, ck, s, chatPath+"/proposals/"+tokens[0], w.body); code != http.StatusBadRequest || body[0] != w.want {
			t.Errorf("the correction %s = %d %q, want 400 %q", w.body, code, body, w.want)
		}
	}
	var spent bool
	r.sql(t, `SELECT used_at IS NOT NULL FROM chat_proposals WHERE token = $1`, &spent, tokens[0])
	if spent {
		t.Fatalf("the wrong corrections spent the proposal %s", tokens[0])
	}
	if code, _, _ := chatPostRaw(t, r, ck, s, chatPath+"/proposals/"+tokens[0], `{"correction":{"eur":11}}`); code != http.StatusOK {
		t.Fatalf("the proposal's own corrected Do it after the wrong ones = %d, want 200", code)
	}
	rows := r.events.all()
	e := rows[len(rows)-1]
	equal(t, "the event", []any{e.Kind, e.Actor}, []any{kernel.EventPoolChanged, "alice"})

	// a press against another tool's proposal corrects nothing
	g.replies = [][]string{{fetchCall(1, "set_autonomy", `{"autonomy":"assisted"}`)}}
	_, _, tokens = chatPost(t, r, ck, s, chatPath, url.Values{"message": {"go assisted"}})
	if code, body, _ := chatPostRaw(t, r, ck, s, chatPath+"/proposals/"+tokens[0], `{"correction":{"eur":11}}`); code != http.StatusBadRequest ||
		body[0] != "You cannot correct a set_autonomy proposal. You can correct only the pool's amount." {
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
	r.sql(t, `UPDATE chat_proposals SET conversation = 0 WHERE token = $1`, nil, tokens[0])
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
	if len(infra.contents) != 1 || len(infra.pulls) != 1 || len(infra.merges) != 1 {
		t.Fatalf("the refusals aside, %d commits, %d pull requests, %d merges", len(infra.contents), len(infra.pulls), len(infra.merges))
	}
}

// A writer who is no approver cannot close a plan with open criteria: the
// refusal names the role and the action that fits, and nothing closes.
func TestCloseADonePlanNeedsAnApprover(t *testing.T) {
	r, _ := newWritesRig(t)
	r.ledger.approvers = []string{"alice"}
	r.cards(t, cardfaces.BoardTask{Task: kernel.Task{ID: "t-lr", Kind: "agent", Status: "done", Track: policy.TrackPlan,
		Repository: "sf/code", IssueNumber: 51, Objective: "Build the links."}})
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

func dependsOn(numbers ...int64) []map[string]any {
	var out []map[string]any
	for _, n := range numbers {
		out = append(out, map[string]any{"number": n, "state": "open", "repository": map[string]any{"owner": "sf", "name": "code"}})
	}
	return out
}

// A tool no confirm names runs at once with its undo token, and the stream
// carries the turn's events in order. The undo restores the old state once.
// The conversation keeps every call with its result, so the next turn replays.
func TestChatAppliedWithUndo(t *testing.T) {
	r, chat, g := newChatRig(t)
	ck, s := r.loggedIn(t)
	before := r.events.count()
	g.replies = [][]string{
		{say("Let me look."), fetchCall(1, "board", "{}")},
		{say("Setting it."), fetchCall(3, "set_accent", `{"task_id":"t-m","accent":"blue"}`)},
		{say("Done.")},
	}
	sent := time.Now()
	_, events, tokens := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"mark #5 blue"}})
	answered := time.Now()
	if len(events) != 9 {
		t.Fatalf("stream length = %d, want 9; events: %v", len(events), events)
	}
	equal(t, "stream text before board", events[0], `text {"text":"Let me look."}`)
	equal(t, "the board's fetch", events[1], schemaEvent(t, r, "ai-software-factory-code", "board"))
	if !strings.HasPrefix(events[2], `tool {"arguments":{},"duration_ms":0,"name":"board","result":"`+defaultPoolRead()+`.\nOpen cards:\nNeeds you (2):`) {
		t.Errorf("board tool line prefix mismatch: %s", events[2])
	}
	equal(t, "stream after board", events[3:], []string{
		`text {"text":"Setting it."}`,
		schemaEvent(t, r, "ai-software-factory-code", "set_accent"),
		`tool {"arguments":{"task_id":"t-m","accent":"blue"},"duration_ms":0,"name":"set_accent","result":"The accent of #5 is set."}`,
		`applied {"result":"The accent of #5 is set.","tool":"set_accent","undo":"TOKEN"}`,
		`text {"text":"Done."}`, `done {}`})
	accentSet := func(accent string) kernel.Event {
		return kernel.Event{Repository: "sf/code", TaskID: "t-m", IssueNumber: 5, Kind: kernel.EventAccentSet, Detail: map[string]any{"accent": accent}}
	}
	// the agent's call in the human's turn names the agent, the press of its undo the human
	byAgent := accentSet("blue")
	byAgent.Actor, byAgent.Detail[kernel.TurnOf] = kernel.ChatUser, "sebastian"
	chatRows(t, r.events, before, "sebastian", byAgent)
	if k, _, _ := r.pg.Task(t.Context(), "t-m"); k.Accent != "blue" {
		t.Fatalf("accent = %q", k.Accent)
	}
	undos, kind, expires := 0, "", time.Time{}
	props, err := r.pg.DB().QueryContext(t.Context(), `SELECT kind, expires_at FROM chat_proposals WHERE token = $1`, tokens[0])
	if err != nil {
		t.Fatal(err)
	}
	for props.Next() {
		undos++
		if err := props.Scan(&kind, &expires); err != nil {
			t.Fatal(err)
		}
		if kind != "undo" || expires.Before(sent.Add(30*time.Minute)) || expires.After(answered.Add(30*time.Minute)) {
			t.Errorf("the undo row = %s expiring %v, want an undo for 30 minutes from the call", kind, expires)
		}
	}
	props.Close()
	if undos != 1 {
		t.Fatalf("undo rows under the token = %d, want 1", undos)
	}
	_, events, _ = chatPost(t, r, ck, s, chatPath+"/undo/"+tokens[0], nil)
	equal(t, "undo", events, []string{`tool {"arguments":{},"duration_ms":0,"name":"undo set_accent","result":"The accent of #5 is back to \"\"."}`,
		`applied {"result":"The accent of #5 is back to \"\".","tool":"set_accent"}`, `done {}`})
	chatRows(t, r.events, before, "sebastian", byAgent, accentSet(""))
	if k, _, _ := r.pg.Task(t.Context(), "t-m"); k.Accent != "" {
		t.Fatalf("accent after the undo = %q", k.Accent)
	}
	if code, _, _ := chatPost(t, r, ck, s, chatPath+"/undo/"+tokens[0], nil); code != http.StatusNotFound {
		t.Fatalf("a second undo = %d, want 404", code)
	}
	chatRows(t, r.events, before, "sebastian", byAgent, accentSet(""))

	g.replies = [][]string{{say("Fine.")}}
	chatPost(t, r, ck, s, chatPath, url.Values{"message": {"and now?"}})
	msgs := replayed(t, g.calls()[3])
	var shape []string
	for _, m := range msgs[1:] {
		line := fmt.Sprintf("%v %q", m["role"], m["content"])
		if calls, ok := m["tool_calls"].([]any); ok {
			f := calls[0].(map[string]any)["function"].(map[string]any)
			line += fmt.Sprintf(" calls %v %v %v", calls[0].(map[string]any)["id"], f["name"], f["arguments"])
		}
		if id, ok := m["tool_call_id"]; ok {
			line = fmt.Sprintf("tool %v %q", id, m["content"])
		}
		shape = append(shape, line)
	}
	rows, err := chat.ChatMessages(t.Context(), "sf/code", "sebastian", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	read := rows[1].ToolCalls[1].ReadAt.UTC().Format("2006-01-02 15:04 UTC")
	equal(t, "the next turn's conversation", shape, []string{
		`user "mark #5 blue"`,
		fmt.Sprintf(`assistant %q calls call_1 tool_schema {"name":"board"}`, earlier("Let me look.")),
		`tool call_1 "[fetched in an earlier turn: the schema stands in your tool list]"`,
		`tool call_2 "[read at ` + read + `, in an earlier turn: its result is left out, as the project may have changed since; call board again for the present]"`,
		fmt.Sprintf(`assistant %q calls call_3 tool_schema {"name":"set_accent"}`, earlier("Setting it.")),
		`tool call_3 "[fetched in an earlier turn: the schema stands in your tool list]"`,
		`tool call_4 "The accent of #5 is set. The human may undo it."`,
		fmt.Sprintf("assistant %q", earlier("Done.")),
		fmt.Sprintf("assistant %q", earlier(`Undo of set_accent: The accent of #5 is back to "".`)),
		`user "and now?"`,
	})
	rec := r.do(httptest.NewRequest(http.MethodGet, chatPath, nil), ck)
	var answer chatGetAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	got := answer.Messages
	var roles []string
	for _, m := range got {
		roles = append(roles, m.Role+" "+m.Content+fmt.Sprint(len(m.ToolCalls)))
	}
	equal(t, "GET", roles, []string{"user mark #5 blue0", "assistant Let me look.2", "assistant Setting it.2", "assistant Done.0",
		"assistant Undo of set_accent: The accent of #5 is back to \"\".0", "user and now?0", "assistant Fine.0"})
	equal(t, "the set_accent's fetch", []string{got[2].ToolCalls[0].Name, got[2].ToolCalls[0].Arguments}, []string{ToolSchemaName, `{"name":"set_accent"}`})
	stored := got[2].ToolCalls[1:]
	if stored[0].ReadAt.Before(time.Now().Add(-time.Minute)) {
		t.Errorf("the stored call's ReadAt = %v, want a fresh read", stored[0].ReadAt)
	}
	if stored[0].At.Before(time.Now().Add(-time.Minute)) || stored[0].At.After(time.Now()) {
		t.Errorf("the stored call's at = %v, want the turn's time", stored[0].At)
	}
	stored[0].ReadAt, stored[0].At, stored[0].Ms = time.Time{}, time.Time{}, 0
	equal(t, "the stored call", stored, []messenger.ChatToolCall{{ID: "call_4", Name: "set_accent",
		Arguments: `{"task_id":"t-m","accent":"blue"}`, Result: "The accent of #5 is set. The human may undo it."}})
}

// dependencyAskRig is the writes rig with #23 t-dc, a closed card of plan
// #30, and #24 t-w, a card its agent delegated, waiting on a human by the
// ask of its closed dependency t-dc.
func dependencyAskRig(t *testing.T) (*rig, cases.Case) {
	t.Helper()
	return endedDependencyRig(t, "closed", casekinds.CaseDependencyClosed)
}

// endedDependencyRig is dependencyAskRig with t-dc in status, t-w at the
// ask of kind.
func endedDependencyRig(t *testing.T, status string, kind casekinds.CaseKind) (*rig, cases.Case) {
	t.Helper()
	r, _ := newWritesRig(t)
	r.cards(t,
		cardfaces.BoardTask{Task: kernel.Task{ID: "t-dc", Kind: "agent", Status: status, Track: policy.TrackDirect, Process: "spec",
			Repository: "sf/code", IssueNumber: 23, Objective: "Prove the binary.", Source: kernel.SourcePlan, Parent: "t-pl", PlanKey: "release"}},
		cardfaces.BoardTask{Task: kernel.Task{ID: "t-w", Kind: "agent", Status: "waiting-human", Track: policy.TrackDirect, Process: "spec",
			Repository: "sf/code", IssueNumber: 24, Objective: "Fix the proof's decode.", Source: kernel.SourceDelegate, Parent: "t-dc"}})
	if err := r.pg.AddTaskDeps(context.Background(), "t-w", []string{"t-dc"}); err != nil {
		t.Fatal(err)
	}
	r.issueDeps = append(r.issueDeps, "sf/code#24 on #23")
	k := r.seat(t, cases.Case{TaskID: "t-w", Kind: kind, StateKey: "t-dc", Problem: "A card this one waits for ended. How should this card go on?",
		Facts: roomyFacts(func(f *cases.CaseFacts) { f.Attempts = 0 })}, true)
	return r, k
}

// Make it wait for a card on the closed dependency's ask is taken: the card
// waits on a human only because of that ask. The card the human names, by
// its number as the field's hint asks or by its task id, takes the closed
// one's place, across the delegation's group, in the store and on the
// issues.
func TestTheClosedDependencysAskTakesTheCardItOffers(t *testing.T) {
	for _, value := range []string{"21", "#21", "t-a"} {
		t.Run(value, func(t *testing.T) {
			r, k := dependencyAskRig(t)
			ck, s := r.loggedIn(t)
			rec := r.do(post("/tasks/t-w/resolve", url.Values{"csrf": {s.csrf}, "case_id": {strconv.FormatInt(k.ID, 10)},
				"action": {cases.ActSetDependency}, cases.ActSetDependency + ".depends_on": {value}}), ck)
			if rec.Code != http.StatusSeeOther {
				t.Fatalf("the press = %d: %s", rec.Code, rec.Body)
			}
			deps, err := r.pg.Dependencies(context.Background(), "t-w")
			if err != nil {
				t.Fatal(err)
			}
			if len(deps) != 1 || deps[0].TaskID != "t-a" {
				t.Fatalf("t-w's edges %+v, want t-a's alone", deps)
			}
			equal(t, "the issue dependencies", r.issueDeps, []string{"sf/code#24 on #21"})
			if got, _ := actedOnce(t, r); got.Res.Action != cases.ActSetDependency {
				t.Fatalf("Act took %+v, want the set", got.Res)
			}
		})
	}
}

// A value that names no card of the project is refused with what to
// enter, in words, not a page that was not found.
func TestTheDependencyFieldRefusesAValueThatNamesNoCard(t *testing.T) {
	for _, tc := range []struct{ value, want string }{
		{"66", "This project has no card #66: name the card to wait for by the number the board shows on it."},
		{"the replacement", `"the replacement" names no card of this project: name the card to wait for by the number the board shows on it, such as #12.`},
	} {
		t.Run(tc.value, func(t *testing.T) {
			r, k := dependencyAskRig(t)
			ck, s := r.loggedIn(t)
			rec := r.do(post("/tasks/t-w/resolve", url.Values{"csrf": {s.csrf}, "case_id": {strconv.FormatInt(k.ID, 10)},
				"action": {cases.ActSetDependency}, cases.ActSetDependency + ".depends_on": {tc.value}}), ck)
			if rec.Code != http.StatusBadRequest || strings.TrimSpace(rec.Body.String()) != tc.want {
				t.Fatalf("the press = %d %q, want 400 %q", rec.Code, rec.Body, tc.want)
			}
			if deps, _ := r.pg.Dependencies(context.Background(), "t-w"); len(deps) != 1 || deps[0].TaskID != "t-dc" {
				t.Fatalf("t-w's edges %+v, want t-dc's untouched", deps)
			}
			if !slices.Equal(r.issueDeps, []string{"sf/code#24 on #23"}) {
				t.Fatalf("the issue dependencies %q, want #23's untouched", r.issueDeps)
			}
		})
	}
}

// A merged card meets a dependency at once, so a wait on it is refused with the
// reason, and no edge is set: the answer never promises a wait that no card has.
func TestAMergedCardIsNoDependencyToWaitFor(t *testing.T) {
	r, k := dependencyAskRig(t)
	r.cards(t, cardfaces.BoardTask{Task: kernel.Task{ID: "t-merged", Kind: "agent", Status: "merged", Track: policy.TrackDirect, Process: "spec",
		Repository: "sf/code", IssueNumber: 26, Objective: "Add the log.", Source: kernel.SourcePlan, Parent: "t-pl", PlanKey: "log"}})
	ck, s := r.loggedIn(t)
	rec := r.do(post("/tasks/t-w/resolve", url.Values{"csrf": {s.csrf}, "case_id": {strconv.FormatInt(k.ID, 10)},
		"action": {cases.ActSetDependency}, cases.ActSetDependency + ".depends_on": {"#26"}}), ck)
	want := "#26 is merged already, so #24 would not wait for it: #24 starts on the branch that holds its work. Name a card that has not merged, or let #24 start."
	if rec.Code != http.StatusConflict || strings.TrimSpace(rec.Body.String()) != want {
		t.Fatalf("the press = %d %q, want 409 %q", rec.Code, rec.Body, want)
	}
	if deps, _ := r.pg.Dependencies(context.Background(), "t-w"); len(deps) != 1 || deps[0].TaskID != "t-dc" {
		t.Fatalf("t-w's edges %+v, want t-dc's untouched", deps)
	}
	equal(t, "the issue dependencies", r.issueDeps, []string{"sf/code#24 on #23"})
}

// A card that merged into its stage's branch holds nothing up for the cards of that stage, so a wait or a
// hold on it is refused there. For any other card its work is not on main yet, so both are taken.
func TestACardMergedOnItsStagesBranchIsWaitedForOutsideTheStage(t *testing.T) {
	const branch = "stage-t-pl-r1"
	card := func(id, status, base string, n int64) cardfaces.BoardTask {
		return cardfaces.BoardTask{Task: kernel.Task{ID: id, Kind: "agent", Status: status, Track: policy.TrackDirect, Process: "spec", Repository: "sf/code",
			IssueNumber: n, Objective: "The card " + id + ".", Source: kernel.SourcePlan, Parent: "t-pl", PlanKey: id, Base: base}}
	}
	r, _ := newWritesRig(t)
	r.cards(t, card("t-there", "merged", branch, 41), card("t-same", "queued", branch, 42), card("t-main", "queued", "", 43))
	_, s := r.loggedIn(t)
	a := actor{s: s, repository: "sf/code", via: kernel.ViaConsole}
	refused := func(err error, why string) bool { return err != nil && strings.Contains(err.Error(), why) }

	const starts, releases = "#41 is merged already, so #42 would not wait for it: #42 starts on the branch that holds its work", "#41 is merged already, so it would release the hold at once"
	if _, err := r.c.dependencyCheck(t.Context(), a, "t-same", "#41", false); !refused(err, starts) {
		t.Errorf("a wait inside the stage: %v, want %q", err, starts)
	}
	if e, err := r.c.dependencyCheck(t.Context(), a, "t-main", "#41", false); err != nil || e.d.ID != "t-there" {
		t.Errorf("a wait of a card on main: %+v, %v; want it taken", e, err)
	}
	for id, why := range map[string]string{"t-same": releases, "t-main": ""} {
		k, _, err := r.pg.Task(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.c.holdCheck(t.Context(), a, k, "#41", "after #41"); why == "" && err != nil || why != "" && !refused(err, why) {
			t.Errorf("a hold of %s until #41: %v, want the refusal %q", id, err, why)
		}
	}
}

// On a failed dependency's ask, too, the card named takes the failed one's
// place.
func TestTheFailedDependencysAskTakesTheCardItNames(t *testing.T) {
	r, k := endedDependencyRig(t, "failed", casekinds.CaseDependencyFailed)
	ck, s := r.loggedIn(t)
	rec := r.do(post("/tasks/t-w/resolve", url.Values{"csrf": {s.csrf}, "case_id": {strconv.FormatInt(k.ID, 10)},
		"action": {cases.ActSetDependency}, cases.ActSetDependency + ".depends_on": {"#21"}}), ck)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("the press = %d: %s", rec.Code, rec.Body)
	}
	if deps, _ := r.pg.Dependencies(context.Background(), "t-w"); len(deps) != 1 || deps[0].TaskID != "t-a" {
		t.Fatalf("t-w's edges %+v, want t-a's alone", deps)
	}
	equal(t, "the issue dependencies", r.issueDeps, []string{"sf/code#24 on #21"})
}

// A card that waits for the revision of a replan that stopped its
// dependency says so on its face, the plan's ask with it, in place of the
// closed card's number.
func TestACardThatWaitsForARevisionSaysSo(t *testing.T) {
	r, _ := newWritesRig(t)
	r.cards(t,
		cardfaces.BoardTask{Task: kernel.Task{ID: "t-dc", Kind: "agent", Status: "closed", Track: policy.TrackDirect, Process: "spec",
			Repository: "sf/code", IssueNumber: 23, Objective: "Prove the binary.", Source: kernel.SourcePlan, Parent: "t-pl", PlanKey: "release"}},
		cardfaces.BoardTask{Task: kernel.Task{ID: "t-w", Kind: "agent", Status: "waiting-deps", Track: policy.TrackDirect, Process: "spec",
			Repository: "sf/code", IssueNumber: 24, Objective: "Fix the proof's decode.", Source: kernel.SourceDelegate, Parent: "t-dc"}})
	if err := r.pg.AddTaskDeps(context.Background(), "t-w", []string{"t-dc"}); err != nil {
		t.Fatal(err)
	}
	line := "waits for the revision of plan #30 that replaces #23, and plan #30 waits on a human's answer to its ask"
	if err := r.pg.SetRevisionWait(context.Background(), "t-w", line); err != nil {
		t.Fatal(err)
	}
	ck, _ := r.loggedIn(t)
	body := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String()
	for _, want := range []string{"waits for the revision of plan ", " that replaces ", "waits on a human&#39;s answer to its ask"} {
		if !strings.Contains(body, want) {
			t.Fatalf("the board lacks %q", want)
		}
	}
}
