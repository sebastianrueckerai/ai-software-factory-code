package messenger_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const pokeWipe = `TRUNCATE chat_messages, chat_conversations, chat_seen, chat_poke_cursor, events, tasks, chain_runs, cases, notify_levels, notify_deliveries, messenger_links CASCADE`

// pokeLine is the chat's line as the poker sees it: a turn runs in the inbox
// of each login busy marks, and landed holds the queued rows handed to land.
type pokeLine struct {
	busy   map[string]bool
	landed map[string][]int64
}

func newPokeLine() *pokeLine { return &pokeLine{busy: map[string]bool{}, landed: map[string][]int64{}} }

func (l *pokeLine) Behind(_, login string, _ int64) (bool, func(...int64)) {
	return l.busy[login], func(ids ...int64) {
		if l.busy[login] {
			l.landed[login] = append(l.landed[login], ids...)
		}
	}
}

type pokeRig struct {
	t     *testing.T
	s     *factoryd.PGStore
	p     *factoryd.Poker
	line  *pokeLine
	ctx   context.Context
	count int
}

func newPokeRig(t *testing.T, name string, tree policy.Tree) *pokeRig {
	t.Helper()
	s := pgStore(t, name, pokeWipe)
	line := newPokeLine()
	return &pokeRig{t: t, s: s, line: line, ctx: t.Context(),
		p: &factoryd.Poker{Store: s, Current: func() policy.Version { return policy.Version{Tree: tree} }, Line: line}}
}

func (r *pokeRig) task(task kernel.Task) {
	r.t.Helper()
	if err := r.s.CreateTask(r.ctx, task); err != nil {
		r.t.Fatal(err)
	}
}

func (r *pokeRig) record(e kernel.Event) {
	r.t.Helper()
	if e.Actor == "" {
		e.Actor, e.Via = kernel.FactoryDecider, kernel.ViaFactoryd
	}
	if _, err := r.s.Record(r.ctx, e); err != nil {
		r.t.Fatal(err)
	}
}

func (r *pokeRig) pass() {
	r.t.Helper()
	if err := r.p.Pass(r.ctx); err != nil {
		r.t.Fatal(err)
	}
}

// inbox is login's inbox rows on repository.
func (r *pokeRig) inbox(repository, login string) []factoryd.ChatMessage {
	r.t.Helper()
	n, err := r.s.EnsureInbox(r.ctx, repository, login)
	if err != nil {
		r.t.Fatal(err)
	}
	rows, err := r.s.ChatMessages(r.ctx, repository, login, n, 500)
	if err != nil {
		r.t.Fatal(err)
	}
	return rows
}

func pokeContents(rows []factoryd.ChatMessage) []string {
	var out []string
	for _, m := range rows {
		out = append(out, m.Content)
	}
	return out
}

func pokeTree(notify ...string) policy.Tree {
	return policy.Tree{Document: policy.Document{Approvers: []string{"anna"}},
		Projects: map[string]policy.ProjectConfig{"code": {Repository: "sf/code", Notify: notify}}}
}

func TestThePokerWritesEachPokeIntoTheNotifyListsInboxes(t *testing.T) {
	r := newPokeRig(t, "poke", pokeTree("sebastian", "bob"))
	r.task(kernel.Task{ID: "t-1", Kind: "agent", Repository: "sf/code", IssueNumber: 603, Status: "waiting-human", Objective: "Session store", Track: "direct"})
	r.task(kernel.Task{ID: "t-2", Kind: "agent", Repository: "sf/other", IssueNumber: 7, Status: "failed", Objective: "Feed page", Track: "direct"})
	asked := kernel.Event{Repository: "sf/code", TaskID: "t-1", Kind: kernel.EventQuestionAsked,
		Detail: map[string]any{"question": "Which store?", "choices": []string{"Postgres", "SQLite"}}}

	r.record(asked) // before the first pass: history
	r.pass()
	if threads, _ := r.s.Conversations(r.ctx, "sf/code", "sebastian"); len(threads) != 0 {
		t.Fatalf("the first pass poked the history: %+v", threads)
	}

	r.record(asked)
	r.record(kernel.Event{Repository: "sf/code", TaskID: "t-1", Kind: kernel.EventCardCommented, Actor: "sebastian", Via: kernel.ViaButton})
	r.record(asked)
	r.record(kernel.Event{Repository: "sf/other", TaskID: "t-2", Kind: kernel.EventTaskEnded, Detail: map[string]any{"state": "failed"}})
	r.record(kernel.Event{Repository: "sf/code", TaskID: "t-1", Kind: kernel.EventTaskEnded, Detail: map[string]any{"state": "closed"}})
	r.pass()
	for _, login := range []string{"sebastian", "bob"} {
		threads, err := r.s.Conversations(r.ctx, "sf/code", login)
		if err != nil || len(threads) != 2 || !threads[0].Inbox || threads[0].Title != factoryd.InboxTitle || threads[0].Unread != 1 ||
			threads[1].Messages != 0 || !threads[1].Current {
			t.Fatalf("%s's threads = %+v, %v, want the inbox with one unread poke and the empty current thread", login, threads, err)
		}
		rows := r.inbox("sf/code", login)
		if len(rows) != 1 {
			t.Fatalf("%s's inbox = %+v, want one row", login, rows)
		}
		got := rows[0]
		if got.Kind != factoryd.MessageEscalation || got.Role != "assistant" || got.BirthKind != kernel.EventQuestionAsked || got.TaskID != "t-1" ||
			got.Content != "#603 (Session store) needs you. Which store?" || !slices.Equal(got.Choices, []string{"Postgres", "SQLite"}) || got.Repeats != 1 {
			t.Fatalf("%s's poke = %+v, want the ask once, repeated once", login, got)
		}
	}
	// the project's own notify list leaves the approver out, and another
	// project's failure goes to its approvers
	if rows := r.inbox("sf/code", "anna"); len(rows) != 0 {
		t.Fatalf("anna's inbox on sf/code = %+v, want none: the notify list names others", rows)
	}
	if rows := r.inbox("sf/other", "anna"); len(rows) != 1 {
		t.Fatalf("the approver's inbox on sf/other = %+v, want the failure", rows)
	}
	var cursor, newest int64
	if err := r.s.DB().QueryRow(`SELECT (SELECT event_id FROM chat_poke_cursor), (SELECT max(id) FROM events)`).Scan(&cursor, &newest); err != nil || cursor != newest {
		t.Fatalf("the cursor = %d, the newest event %d (%v): want them equal", cursor, newest, err)
	}

	// a later question on the same card is a new poke, not a repeat
	r.record(kernel.Event{Repository: "sf/code", TaskID: "t-1", Kind: kernel.EventQuestionAsked, Detail: map[string]any{"question": "Which port?"}})
	r.pass()
	rows := r.inbox("sf/code", "bob")
	if len(rows) != 2 || rows[1].Content != "#603 (Session store) needs you. Which port?" || rows[1].Repeats != 0 {
		t.Fatalf("bob's inbox = %+v, want the second question as its own row", rows)
	}

	// its withdrawal is the inbox's newest row
	r.record(kernel.Event{Repository: "sf/code", TaskID: "t-1", Kind: kernel.EventQuestionWithdrawn, Detail: map[string]any{"question": "Which port?", "reason": "the checks failed"}})
	r.pass()
	rows = r.inbox("sf/code", "bob")
	if len(rows) != 3 || rows[2].Kind != factoryd.MessagePoke || rows[2].Content != "#603 (Session store) needs you no more: the checks failed." {
		t.Fatalf("bob's inbox = %+v, want the withdrawal as its newest row", rows)
	}

	// a turn runs in bob's inbox: his poke waits queued behind it and goes
	// to the line to land; sebastian's lands at once
	r.line.busy["bob"] = true
	r.record(kernel.Event{Repository: "sf/code", TaskID: "t-1", Kind: kernel.EventTaskEnded, Detail: map[string]any{"state": "done"}})
	r.pass()
	const done = "Nothing for you. #603 (Session store) is done and live. It cost 0.00 EUR."
	rows = r.inbox("sf/code", "bob")
	if len(rows) != 4 || !rows[3].Queued || rows[3].Content != done || !slices.Equal(r.line.landed["bob"], []int64{rows[3].ID}) {
		t.Fatalf("bob's inbox = %+v, landed %v: want the poke queued as its newest row and its id handed to the line", rows, r.line.landed["bob"])
	}
	mine := r.inbox("sf/code", "sebastian")
	if last := mine[len(mine)-1]; last.Queued || last.Content != done || r.line.landed["sebastian"] != nil {
		t.Fatalf("sebastian's newest row = %+v, landed %v: want the poke at once", last, r.line.landed["sebastian"])
	}

	// a merged card informs once at its merge, its words the chain's facts
	// as the pass reads them: a red chain names the repair card on it
	finished := time.Now()
	merged := kernel.Task{ID: "t-3", Kind: "agent", Repository: "sf/code", IssueNumber: 604, PRNumber: 9, Status: "merged", FinishedAt: &finished, Objective: "Feed page", Track: "direct"}
	r.task(merged)
	// an earlier repair card, merged, stands beside the acting one: its fix
	// is in main, so it is no longer on the red
	old := merged
	old.ID, old.Source, old.IssueNumber, old.PRNumber = "t-r0", kernel.SourceChainRepair, 1100, 0
	r.task(old)
	repair := merged
	repair.ID, repair.Status, repair.Source, repair.IssueNumber, repair.PRNumber = "t-r", "queued", kernel.SourceChainRepair, 1139, 0
	r.task(repair)
	if err := r.s.RecordChainRun(r.ctx, "sf/code", 9, "ffeeddccb00112233445566778899aabbccddeeff", 21, 0, "failure"); err != nil {
		t.Fatal(err)
	}
	r.record(kernel.Event{Repository: "sf/code", TaskID: "t-3", Kind: kernel.EventPullRequestMerged, Actor: "sebastian", Via: kernel.ViaButton,
		Detail: map[string]any{"pr": float64(9), "by": factoryd.MergeUser}})
	r.pass()
	rows = r.inbox("sf/code", "bob")
	if len(rows) != 5 || rows[4].Content != "Nothing for you. #604 (Feed page) is merged, and the checks on main failed. #1139 repairs them." {
		t.Fatalf("bob's inbox = %+v, want the merged inform naming the repair as its newest row", rows)
	}
}

func TestThePokerPassReadsMoreThanOneBatch(t *testing.T) {
	r := newPokeRig(t, "poke", pokeTree("bob"))
	r.task(kernel.Task{ID: "t-1", Kind: "agent", Repository: "sf/code", IssueNumber: 1, Status: "running", Objective: "Pages", Track: "direct"})
	r.pass()
	const events = 130
	for i := range events {
		r.record(kernel.Event{Repository: "sf/code", TaskID: "t-1", Kind: kernel.EventQuestionAsked,
			Detail: map[string]any{"question": "Question " + string(rune('A'+i%26)) + string(rune('a'+i/26))}})
	}
	r.pass()
	if rows := r.inbox("sf/code", "bob"); len(rows) != events {
		t.Fatalf("bob's inbox holds %d rows, want all %d asks of two batches", len(rows), events)
	}
}

func TestTheMergedInformReachesACardOnItsWayToMerged(t *testing.T) {
	tree := policy.Tree{Document: policy.Document{Approvers: []string{"bob"}}, Projects: map[string]policy.ProjectConfig{
		"code": {Repository: "sf/code", Notify: []string{"bob"}},
		"demo": {Repository: "sf/demo", Notify: []string{"bob"}, Chain: policy.ChainConfig{Mode: "none"}},
	}}
	r := newPokeRig(t, "poke", tree)
	tasks := []kernel.Task{
		{ID: "t-rev", Kind: "agent", Repository: "sf/code", IssueNumber: 601, PRNumber: 9, Status: "in-review", Objective: "Feed page", Track: "direct"},
		{ID: "t-cls", Kind: "agent", Repository: "sf/code", IssueNumber: 602, PRNumber: 10, Status: "closing", Objective: "Feed page", Track: "direct"},
		{ID: "t-roll", Kind: "agent", Repository: "sf/code", IssueNumber: 603, PRNumber: 11, Status: "closing", Source: kernel.SourceRoll, Objective: "roll", Track: "direct"},
		{ID: "t-none", Kind: "agent", Repository: "sf/demo", IssueNumber: 604, PRNumber: 3, Status: "closing", Objective: "Feed page", Track: "direct"},
		{ID: "t-gone", Kind: "agent", Repository: "sf/gone", IssueNumber: 605, PRNumber: 4, Status: "closing", Objective: "Feed page", Track: "direct"},
	}
	for _, task := range tasks {
		r.task(task)
	}
	r.pass()
	for _, task := range tasks {
		r.record(kernel.Event{Repository: task.Repository, TaskID: task.ID, Kind: kernel.EventPullRequestMerged, Actor: factoryd.MergeUser, Via: kernel.ViaFactoryd,
			Detail: map[string]any{"pr": float64(task.PRNumber), "by": factoryd.MergeUser}})
	}
	r.pass()
	var got []string
	for _, repository := range []string{"sf/code", "sf/demo", "sf/gone"} {
		got = append(got, pokeContents(r.inbox(repository, "bob"))...)
	}
	want := []string{"Nothing for you. #601 (Feed page) is merged. The checks on main run now.", "Nothing for you. #602 (Feed page) is merged. The checks on main run now."}
	if !slices.Equal(got, want) {
		t.Fatalf("bob's inboxes = %q, want %q", got, want)
	}
}

func TestALevelChangePokesTheOthersAndNotTheMemberWhoSetIt(t *testing.T) {
	r := newPokeRig(t, "poke", pokeTree("sebastian", "bob"))
	r.pass()
	r.record(kernel.Event{Repository: "sf/code", Kind: kernel.EventAutonomyChanged, Actor: "sebastian", Via: kernel.ViaButton,
		Detail: map[string]any{"from": "manual", "to": "assisted"}})
	r.pass()
	if rows := r.inbox("sf/code", "bob"); len(rows) != 1 || rows[0].Content != "Nothing for you. sebastian set the autonomy from manual to assisted." {
		t.Fatalf("bob's inbox = %+v, want the level change", rows)
	}
	if rows := r.inbox("sf/code", "sebastian"); len(rows) != 0 {
		t.Fatalf("sebastian's inbox = %+v, want his own level change kept out", rows)
	}
}

// The member who sets the autonomy hears nothing of it even when an explicit
// level of all would join them to every poke of the project.
func TestALevelChangeKeepsItsMemberOutWhoseLevelJoinsEveryPoke(t *testing.T) {
	r := newPokeRig(t, "poke", pokeTree("bob"))
	if err := r.s.SetNotifyLevel(r.ctx, "sebastian", "sf/code", factoryd.LevelAll); err != nil {
		t.Fatal(err)
	}
	r.pass()
	r.record(kernel.Event{Repository: "sf/code", Kind: kernel.EventAutonomyChanged, Actor: "sebastian", Via: kernel.ViaButton,
		Detail: map[string]any{"from": "manual", "to": "assisted"}})
	r.pass()
	if rows := r.inbox("sf/code", "bob"); len(rows) != 1 {
		t.Fatalf("bob's inbox = %+v, want the level change", rows)
	}
	if rows := r.inbox("sf/code", "sebastian"); len(rows) != 0 {
		t.Fatalf("sebastian's inbox = %+v, want his own level change kept out", rows)
	}
}

func TestAnEventThatPokesNobodyOnlyMovesTheCursor(t *testing.T) {
	r := newPokeRig(t, "poke", pokeTree("bob"))
	r.pass()
	r.record(kernel.Event{Repository: "sf/code", Kind: kernel.EventAutonomyChanged, Actor: "bob", Via: kernel.ViaButton,
		Detail: map[string]any{"from": "assisted", "to": "assisted"}})
	r.pass()
	var cursor, newest int64
	if err := r.s.DB().QueryRow(`SELECT (SELECT event_id FROM chat_poke_cursor), (SELECT max(id) FROM events)`).Scan(&cursor, &newest); err != nil || cursor != newest {
		t.Fatalf("the cursor = %d, the newest event %d (%v): want them equal", cursor, newest, err)
	}
	if rows := r.inbox("sf/code", "bob"); len(rows) != 0 {
		t.Fatalf("bob's inbox = %+v, want none", rows)
	}
}

func TestAStrandedHoldPokesTheHumanOnce(t *testing.T) {
	r := newPokeRig(t, "poke", pokeTree("sebastian"))
	at := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	card := func(id string, n int64, status string) kernel.Task {
		return kernel.Task{ID: id, Kind: "agent", Repository: "sf/code", IssueNumber: n, Status: status, Objective: "Card " + id, Track: "direct"}
	}
	for _, k := range []kernel.Task{card("t-held", 6, "queued"), card("t-held2", 8, "queued"), card("t-free", 9, "queued"), card("t-rel", 31, "failed"), card("t-rel2", 33, "running")} {
		r.task(k)
	}
	for id, release := range map[string]string{"t-held": "t-rel", "t-held2": "t-rel2"} {
		if ok, err := r.s.SetCardHold(r.ctx, id, kernel.CardHold{Reason: "after the pg split", Release: release, By: "sebastian", At: at}); err != nil || !ok {
			t.Fatalf("hold %s: %v, %v", id, ok, err)
		}
	}
	r.pass()
	stranded := func(task, release, status string) kernel.Event {
		return kernel.Event{Repository: "sf/code", TaskID: task, Kind: kernel.EventCardHoldStranded,
			Detail:      map[string]any{"release_task": release, "release": "#31 (plan #30)", "release_issue": float64(31), "status": status},
			IdentityKey: metrics.IdentityKey(kernel.EventCardHoldStranded, task, release, status)}
	}
	r.record(stranded("t-held", "t-rel", "failed"))
	r.record(stranded("t-held", "t-rel", "failed")) // the end repeats: the identity key drops the second
	r.record(stranded("t-held2", "t-other", "closed"))
	r.record(stranded("t-free", "t-rel", "closed"))
	r.pass()
	var held []factoryd.ChatMessage
	for _, m := range r.inbox("sf/code", "sebastian") {
		if m.BirthKind == kernel.EventCardHoldStranded {
			held = append(held, m)
		}
	}
	const want = "#6 (Card t-held) stays on hold: its release card #31 (plan #30) failed. Retry #31 or release the hold."
	if len(held) != 1 || held[0].Kind != factoryd.MessagePoke || held[0].TaskID != "t-held" || held[0].Content != want || held[0].Repeats != 0 || len(held[0].Choices) != 0 {
		t.Fatalf("the hold's pokes = %+v, want one inform about #6: %q", held, want)
	}
	if got := factoryd.AskPlan(pokeTree("sebastian"), "sf/code", held[0]).RowLevel; got != factoryd.LevelNeedsYou {
		t.Errorf("the poke's delivery level = %q, want needs-you", got)
	}
	for _, id := range []string{"t-held", "t-held2"} {
		if open, err := r.s.OpenCasesOf(r.ctx, id); err != nil || len(open) != 0 {
			t.Errorf("%s's open cases = %+v, %v, want none", id, open, err)
		}
	}
}

func TestACardsOwnThreadTakesEveryLaterAskBesideTheInbox(t *testing.T) {
	r := newPokeRig(t, "poke", pokeTree("sebastian", "bob"))
	r.task(kernel.Task{ID: "t-1", Kind: "agent", Repository: "sf/code", IssueNumber: 603, Status: "waiting-human", Objective: "Session store", Track: "direct"})
	thread, err := r.s.EnsureCardThread(r.ctx, "sf/code", "sebastian", "t-1")
	if err != nil {
		t.Fatal(err)
	}
	r.pass() // the first pass sets the cursor
	ask := func(question string) {
		t.Helper()
		r.record(kernel.Event{Repository: "sf/code", TaskID: "t-1", Kind: kernel.EventQuestionAsked,
			Detail: map[string]any{"question": question, "choices": []string{"Postgres", "SQLite"}}})
		r.pass()
	}
	ask("Which store?")
	ask("Which port?")
	inbox, err := r.s.EnsureInbox(r.ctx, "sf/code", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	for _, th := range []struct {
		name string
		n    int64
	}{{"inbox", inbox}, {"card thread", thread}} {
		rows, err := r.s.ChatMessages(r.ctx, "sf/code", "sebastian", th.n, 10)
		if err != nil || len(rows) != 2 {
			t.Fatalf("sebastian's %s after two asks = %d rows (%v), want 2", th.name, len(rows), err)
		}
		for i, want := range []string{"#603 (Session store) needs you. Which store?", "#603 (Session store) needs you. Which port?"} {
			if rows[i].Content != want || rows[i].Kind != factoryd.MessageEscalation || rows[i].TaskID != "t-1" {
				t.Fatalf("the %s's row %d = %+v, want the ask %q", th.name, i, rows[i], want)
			}
		}
	}
	// the same ask again counts on the card thread's row too
	ask("Which port?")
	rows, err := r.s.ChatMessages(r.ctx, "sf/code", "sebastian", thread, 10)
	if err != nil || len(rows) != 2 || rows[1].Repeats != 1 {
		t.Fatalf("the card thread after a repeat = %+v, %v, want two rows, the last repeated once", rows, err)
	}
}

func TestTheLoopPokesOnItsInterval(t *testing.T) {
	r := newPokeRig(t, "poke", pokeTree("bob"))
	r.task(kernel.Task{ID: "t-1", Kind: "agent", Repository: "sf/code", IssueNumber: 1, Status: "running", Objective: "Pages", Track: "direct"})
	r.pass()
	r.record(kernel.Event{Repository: "sf/code", TaskID: "t-1", Kind: kernel.EventQuestionAsked, Detail: map[string]any{"question": "Which store?"}})
	ctx, cancel := context.WithCancel(r.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.p.Loop(ctx, 10*time.Millisecond)
	}()
	deadline := time.Now().Add(30 * time.Second)
	for len(r.inbox("sf/code", "bob")) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the loop poked nothing within 30 s")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
}
