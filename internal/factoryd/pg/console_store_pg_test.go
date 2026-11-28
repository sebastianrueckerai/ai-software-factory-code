package pg

import (
	"context"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

// A card's change is live when a green run covers it (roadmap 297): the
// run that carried its pull request exists and the newest green main run —
// any row, the head row's status the run's own AND every required context —
// sits at or after it, so a green run after its own red carry run deploys
// it. The finished page holds a done card until then, and done cards are
// final on the board. A card the chain names at no run is live only while
// it finished before the chain began recording; a card without a pull
// request has nothing to deploy. Requires a disposable Postgres
// (FACTORYD_TEST_DATABASE_URL).
func TestChainCoverageHoldsTheCard(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "pg_console_store"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer s.PgDB().Close()
	if _, err := s.PgDB().ExecContext(ctx, `TRUNCATE tasks, sessions, intake_events, chain_runs CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	for _, tk := range []Task{
		{ID: "t-hold", Status: "done", PRNumber: 7, Track: "direct"},
		{ID: "t-era", Status: "done", PRNumber: 8, Track: "direct"},
		{ID: "t-nopr", Status: "done", PRNumber: 0, Track: "direct"},
		{ID: "t-merged", Status: "merged", PRNumber: 9, Track: "direct"},
	} {
		tk.BudgetEUR, tk.Repository, tk.Kind = 1, "sf/r", "agent"
		if err := s.CreateTask(ctx, tk); err != nil {
			t.Fatalf("CreateTask %s: %v", tk.ID, err)
		}
	}
	if _, err := s.PgDB().ExecContext(ctx, `UPDATE tasks SET finished_at = now() - interval '20 minutes' WHERE id = 't-hold';
		UPDATE tasks SET finished_at = now() - interval '25 minutes' WHERE id = 't-nopr';
		UPDATE tasks SET finished_at = now() - interval '90 minutes' WHERE id = 't-era';
		UPDATE tasks SET finished_at = now() - interval '30 minutes' WHERE id = 't-merged'`); err != nil {
		t.Fatalf("stamp finished_at: %v", err)
	}
	// the rows as the poller records them, in run order: a green head, then
	// run 10 carries pr 7 and fails, head row and all
	for _, row := range []struct {
		pr     int64
		sha    string
		run    int64
		status string
	}{
		{0, "e9", 9, "success"},
		{7, "e10", 10, "failure"},
		{0, "e10", 10, "failure"},
	} {
		if err := s.RecordChainRun(ctx, "sf/r", row.pr, row.sha, row.run, 0, row.status); err != nil {
			t.Fatalf("RecordChainRun pr %d: %v", row.pr, err)
		}
	}
	live := func(id string) bool {
		t.Helper()
		b, ok, err := s.BoardTask(ctx, id)
		if err != nil || !ok {
			t.Fatalf("BoardTask(%s) = %v, %v", id, ok, err)
		}
		return b.ChainLive
	}
	board := func(want ...string) {
		t.Helper()
		got, err := s.BoardTasks(ctx, "sf/r")
		if err != nil {
			t.Fatalf("BoardTasks: %v", err)
		}
		var ids []string
		for _, tk := range got {
			ids = append(ids, tk.ID)
		}
		if !slices.Equal(ids, want) {
			t.Fatalf("BoardTasks = %v, want %v", ids, want)
		}
	}
	finished := func(want ...string) {
		t.Helper()
		got, _, err := s.FinishedTasks(ctx, FinishedQuery{Repository: "sf/r", Statuses: FinalStatuses, Since: time.Now().Add(-7 * 24 * time.Hour)})
		if err != nil {
			t.Fatalf("FinishedTasks: %v", err)
		}
		var ids []string
		for _, tk := range got {
			ids = append(ids, tk.ID)
		}
		if !slices.Equal(ids, want) {
			t.Fatalf("FinishedTasks = %v, want %v", ids, want)
		}
	}
	// no green run at or after pr 7's carry run: the finished page holds
	// the card; t-era finished before the chain began recording, t-nopr
	// never opened a pull request
	board("t-merged")
	finished("t-nopr", "t-era")
	if live("t-hold") {
		t.Fatal("the carried card reads live before a green run covers it")
	}
	if !live("t-era") || !live("t-nopr") {
		t.Fatal("the grandfathered and the pull-request-less card read not live")
	}
	if live("t-merged") {
		t.Fatal("the uncarried merged card reads live: every row of its repository was written after its merge, but only a done card is grandfathered")
	}
	// a green head run after the carry run covers the change
	if err := s.RecordChainRun(ctx, "sf/r", 0, "e12", 12, 0, "success"); err != nil {
		t.Fatalf("RecordChainRun run 12: %v", err)
	}
	board("t-merged")
	finished("t-hold", "t-nopr", "t-era")
	if !live("t-hold") {
		t.Fatal("the carried card reads not live once a green run covers it")
	}
}

// The board and the card's chain facts speak the forge's run numbers, not
// the API ids the store keeps: a row with run_id 3356 and run_index 2260
// projects ChainRun 2260, ChainFacts' runs read run_index too, and the
// done card's cover comparison reads number against number — a green run
// numbered 2259 against a carry of 2260 holds the card, one numbered 2260
// covers it. A row without its number (0) projects 0, the board's "no
// link". Requires a disposable Postgres (FACTORYD_TEST_DATABASE_URL).
func TestTheBoardSpeaksTheForgesRunNumbers(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "pg_console_store"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer s.PgDB().Close()
	if _, err := s.PgDB().ExecContext(ctx, `TRUNCATE tasks, sessions, intake_events, chain_runs CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	for _, tk := range []Task{
		{ID: "t-done", Status: "done", PRNumber: 7},
		{ID: "t-zero", Status: "done", PRNumber: 7},
	} {
		tk.BudgetEUR, tk.Repository, tk.Kind, tk.Track = 1, "sf/r", "agent", "direct"
		if tk.ID == "t-zero" {
			tk.Repository = "sf/z"
		}
		if err := s.CreateTask(ctx, tk); err != nil {
			t.Fatalf("CreateTask %s: %v", tk.ID, err)
		}
	}
	if _, err := s.PgDB().ExecContext(ctx, `UPDATE tasks SET finished_at = now() - interval '20 minutes'`); err != nil {
		t.Fatalf("stamp finished_at: %v", err)
	}
	// the carry row: the forge's number 2260 on API id 3356
	if err := s.RecordChainRun(ctx, "sf/r", 7, "a1", 3356, 2260, "failure"); err != nil {
		t.Fatalf("RecordChainRun: %v", err)
	}
	// a row that never learned its number
	if err := s.RecordChainRun(ctx, "sf/z", 7, "z1", 4000, 0, "failure"); err != nil {
		t.Fatalf("RecordChainRun sf/z: %v", err)
	}
	b, ok, err := s.BoardTask(ctx, "t-zero")
	if err != nil || !ok {
		t.Fatalf("BoardTask(t-zero) = %v, %v", ok, err)
	}
	if b.ChainRun != 0 {
		t.Fatalf("a row without its number projects ChainRun %d; want 0", b.ChainRun)
	}
	b, ok, err = s.BoardTask(ctx, "t-done")
	if err != nil || !ok {
		t.Fatalf("BoardTask(t-done) = %v, %v", ok, err)
	}
	if b.ChainRun != 2260 {
		t.Fatalf("ChainRun = %d; want the forge's number 2260, not the API id 3356", b.ChainRun)
	}
	if b.ChainLive {
		t.Fatal("the card reads live with no green run at all")
	}
	// a green head numbered below the carry holds the card
	if err := s.RecordChainHead(ctx, "sf/r", "a2", 3355, 2259, "success"); err != nil {
		t.Fatalf("RecordChainHead: %v", err)
	}
	b, _, _ = s.BoardTask(ctx, "t-done")
	if b.ChainGreen != 2259 || b.ChainLive {
		t.Fatalf("green %d, live %v; want green 2259 holding the card", b.ChainGreen, b.ChainLive)
	}
	f, err := s.ChainFacts(ctx, "sf/r", 7)
	if err != nil {
		t.Fatalf("ChainFacts: %v", err)
	}
	if f.CarryRun != 2260 || f.HeadRun != 2259 || f.GreenRun != 2259 {
		t.Fatalf("facts carry %d head %d green %d; want the numbers 2260, 2259, 2259", f.CarryRun, f.HeadRun, f.GreenRun)
	}
	// a green head numbered at the carry covers it
	if err := s.RecordChainHead(ctx, "sf/r", "a3", 3358, 2260, "success"); err != nil {
		t.Fatalf("RecordChainHead: %v", err)
	}
	b, _, err = s.BoardTask(ctx, "t-done")
	if err != nil {
		t.Fatalf("BoardTask: %v", err)
	}
	if b.ChainGreen != 2260 || !b.ChainLive {
		t.Fatalf("green %d, live %v; want green 2260 covering the card", b.ChainGreen, b.ChainLive)
	}
}

// The reconciler over the real store, ending through the runner's EndCovered:
// a merged card a green run covers ends done, one the chain has not
// covered yet stays merged, the covered card's task_ended event and its
// done poke land once, and a second tick changes nothing. Requires a
// disposable Postgres (FACTORYD_TEST_DATABASE_URL).
func TestTheReconcilerEndsACoveredMergedCardOnce(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "pg_console_store"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer s.PgDB().Close()
	if _, err := s.PgDB().ExecContext(ctx, `TRUNCATE tasks, sessions, intake_events, chain_runs, alerts, events,
		chat_messages, chat_conversations, chat_seen, chat_poke_cursor CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	for _, tk := range []Task{
		{ID: "t-live", PRNumber: 7, Track: "direct"},
		{ID: "t-wait", PRNumber: 8, Track: "direct"},
	} {
		tk.Status, tk.BudgetEUR, tk.Repository, tk.Kind, tk.Objective = "merged", 1, "sf/r", "agent", "Feed page"
		if err := s.CreateTask(ctx, tk); err != nil {
			t.Fatalf("CreateTask %s: %v", tk.ID, err)
		}
	}
	// pr 7 rode the green run 10; pr 8 rides run 12, still running
	for _, row := range []struct {
		pr     int64
		sha    string
		run    int64
		status string
	}{
		{7, "e10", 10, "success"},
		{0, "e10", 10, "success"},
		{8, "e12", 12, "pending"},
		{0, "e12", 12, "pending"},
	} {
		if err := s.RecordChainRun(ctx, "sf/r", row.pr, row.sha, row.run, row.run, row.status); err != nil {
			t.Fatalf("RecordChainRun pr %d: %v", row.pr, err)
		}
	}
	hub := &forgejoHub{nextID: 100, mainHead: "m0"}
	fj := &Forgejo{BaseURL: hub.srv(t).URL, BotUser: "factory-agent", BotPassword: "bot-pw"}
	ll := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"keys":[],"total_pages":0}`)
	}))
	t.Cleanup(ll.Close)
	r, err := NewRunner(testRunnerConfig(), s, newFakeKube(), fj, &Completion{Store: s, Forgejo: fj, LiteLLM: &LiteLLMAdmin{BaseURL: ll.URL, MasterKey: "mk"}},
		&fakeObjectStore{}, testSupervisorModel("http://127.0.0.1:1"))
	if err != nil {
		t.Fatal(err)
	}
	tree := policy.Tree{Projects: map[string]policy.ProjectConfig{"r": {Repository: "sf/r", Notify: []string{"bob"}}}}
	poker := &Poker{Store: s, Current: func() policy.Version { return policy.Version{Tree: tree} }, Line: &busyLine{busy: map[string]bool{}, landed: map[string][]int64{}}}
	if err := poker.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	p := &ChainPoller{Store: s, End: r.EndCovered}
	p.PgOnce()
	for range 2 {
		p.PgReconcile(ctx, "sf/r")
	}
	for id, want := range map[string]string{"t-live": "done", "t-wait": "merged"} {
		if got, _, err := s.Task(ctx, id); err != nil || got.Status != want {
			t.Fatalf("%s = %q, %v; want %s", id, got.Status, err, want)
		}
	}
	var ended []string
	rows, err := s.PgDB().QueryContext(ctx, `SELECT task_id || ' ' || (detail->>'reason') FROM events WHERE kind = $1 ORDER BY id`, EventTaskEnded)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var e string
		if err := rows.Scan(&e); err != nil {
			t.Fatal(err)
		}
		ended = append(ended, e)
	}
	if !slices.Equal(ended, []string{"t-live live: covered by CI run 10"}) {
		t.Fatalf("task_ended rows = %q, want one for t-live naming run 10", ended)
	}
	if err := poker.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	inbox, err := s.EnsureInbox(ctx, "sf/r", "bob")
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := s.ChatMessages(ctx, "sf/r", "bob", inbox, 10)
	if err != nil || len(msgs) != 1 || msgs[0].Content != "Nothing for you. “Feed page” is done and live. It cost 0.00 EUR." || msgs[0].Repeats != 0 {
		t.Fatalf("bob's inbox = %+v, %v; want the one done poke of t-live, unrepeated", msgs, err)
	}
}

// A stalled head surfaces on the cards it holds (Task 6's ruling): the
// poller's stall writes the carried rows of the stalled commit too, so a
// merged card reads ChainState stalled — the board's amber — until the
// run concludes and its refresh clears it. Requires a disposable
// Postgres (FACTORYD_TEST_DATABASE_URL).
func TestStalledHeadSurfacesOnTheCard(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "pg_console_store"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer s.PgDB().Close()
	if _, err := s.PgDB().ExecContext(ctx, `TRUNCATE tasks, sessions, intake_events, chain_runs CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	tk := Task{ID: "t-hold", Status: "merged", PRNumber: 7, BudgetEUR: 1, Repository: "sf/r", Kind: "agent", Track: "direct"}
	if err := s.CreateTask(ctx, tk); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	// run 15 carries pr 7 and sits pending as the head
	for _, row := range []struct {
		pr     int64
		sha    string
		run    int64
		status string
	}{
		{7, "e15", 15, "pending"},
		{0, "e15", 15, "pending"},
	} {
		if err := s.RecordChainRun(ctx, "sf/r", row.pr, row.sha, row.run, 0, row.status); err != nil {
			t.Fatalf("RecordChainRun pr %d: %v", row.pr, err)
		}
	}
	p := &ChainPoller{Store: s, Policy: func() policy.Version { return policy.Version{} }, Own: Repo{Owner: "sf", Name: "r"}}
	p.PgStalled(ctx, "sf/r", "e15")
	state := func() string {
		t.Helper()
		b, ok, err := s.BoardTask(ctx, "t-hold")
		if err != nil || !ok {
			t.Fatalf("BoardTask = %v, %v", ok, err)
		}
		return b.ChainState
	}
	if got := state(); got != "stalled" {
		t.Fatalf("ChainState = %q, want stalled", got)
	}
	// the run concludes: the refresh the conclusion writes clears the card
	if err := s.RefreshChainStatus(ctx, "sf/r", "e15", "success"); err != nil {
		t.Fatalf("RefreshChainStatus: %v", err)
	}
	if got := state(); got != "success" {
		t.Fatalf("ChainState = %q, want the concluded run's status", got)
	}
}

// seedMergedCards truncates the store and files the cards the merge-commit
// reads are tested over.
func seedMergedCards(t *testing.T, ctx context.Context) *PGStore {
	t.Helper()
	s, err := OpenStore(ctx, schematest.DSN(t, "pg_console_store"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { s.PgDB().Close() })
	if _, err := s.PgDB().ExecContext(ctx, `TRUNCATE tasks, sessions, intake_events, chain_runs, alerts, events CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	for _, c := range []struct {
		id, repo, status, commit string
		pr                       int64
	}{
		{"t-a", "sf/r", "merged", "m-a", 7},
		{"t-b", "sf/r", "done", "m-b", 8},
		{"t-c", "sf/r", "in-review", "m-c", 9},
		{"t-nocommit", "sf/r", "merged", "", 10},
		{"t-nopr", "sf/r", "merged", "m-d", 0},
		{"t-other", "sf/other", "merged", "m-e", 7},
	} {
		tk := Task{ID: c.id, PRNumber: c.pr, Status: c.status, BudgetEUR: 1, Repository: c.repo, Kind: "agent", Objective: "x", Track: "direct"}
		if err := s.CreateTask(ctx, tk); err != nil {
			t.Fatalf("CreateTask %s: %v", c.id, err)
		}
		if c.commit != "" {
			if err := s.SetTaskMergeCommit(ctx, c.id, c.commit); err != nil {
				t.Fatal(err)
			}
		}
	}
	return s
}

// MergedCardCommits maps each of the given merge commits to its card's
// pull request: a card without a pull request or of another repository
// is left out, and a commit not asked for stays out. Requires a disposable
// Postgres (FACTORYD_TEST_DATABASE_URL).
func TestMergedCardCommitsListsMergedCards(t *testing.T) {
	ctx := context.Background()
	s := seedMergedCards(t, ctx)
	got, err := s.MergedCardCommits(ctx, "sf/r", []string{"m-a", "m-b", "m-c", "m-d", "m-e", "m-x"})
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]int64{"m-a": 7, "m-b": 8, "m-c": 9}; !maps.Equal(got, want) {
		t.Fatalf("MergedCardCommits = %v, want %v", got, want)
	}
	if got, err = s.MergedCardCommits(ctx, "sf/r", []string{"m-b"}); err != nil || !maps.Equal(got, map[string]int64{"m-b": 8}) {
		t.Fatalf("MergedCardCommits of m-b = %v, %v", got, err)
	}
}

// UncarriedMerged lists the merged cards with a pull request and no
// carry row, the merge commit recorded or not. Requires a disposable
// Postgres (FACTORYD_TEST_DATABASE_URL).
func TestUncarriedMergedListsOnlyRowlessCards(t *testing.T) {
	ctx := context.Background()
	s := seedMergedCards(t, ctx)
	ids := func(repository string) []string {
		t.Helper()
		cards, err := s.UncarriedMerged(ctx, repository)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, c := range cards {
			out = append(out, c.ID)
		}
		return out
	}
	if got := ids("sf/r"); !slices.Equal(got, []string{"t-a", "t-nocommit"}) {
		t.Fatalf("UncarriedMerged = %v, want t-a and t-nocommit: merged with a pull request and no row, the merge commit or none", got)
	}
	if err := s.RecordChainRun(ctx, "sf/r", 7, "e1", 3, 0, "success"); err != nil {
		t.Fatal(err)
	}
	if got := ids("sf/r"); !slices.Equal(got, []string{"t-nocommit"}) {
		t.Fatalf("UncarriedMerged = %v, want t-nocommit alone once t-a has a row", got)
	}
	if got := ids("sf/other"); !slices.Equal(got, []string{"t-other"}) {
		t.Fatalf("UncarriedMerged of sf/other = %v, want t-other: the row of pr 7 in sf/r is not its", got)
	}
}

// A card moved to merged carries the merge's stamp, the clock the
// uncarried alert reads; chain_uncarried rows stand once per card and
// resolve when their fingerprint no longer stands. Requires a disposable
// Postgres (FACTORYD_TEST_DATABASE_URL).
func TestUncarriedAlertRowsStandOncePerCard(t *testing.T) {
	ctx := context.Background()
	s := seedMergedCards(t, ctx)
	if err := s.TransitionTask(ctx, "t-c", []string{"in-review"}, "merged"); err != nil {
		t.Fatal(err)
	}
	cards, err := s.UncarriedMerged(ctx, "sf/r")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cards {
		if c.ID == "t-c" && (c.FinishedAt == nil || time.Since(*c.FinishedAt) > time.Minute) {
			t.Fatalf("t-c merged with finished_at %v, want the merge's stamp", c.FinishedAt)
		}
	}
	for _, id := range []string{"t-a", "t-a", "t-nocommit"} {
		if _, err := s.InsertAlert(ctx, Alert{Kind: AlertChainUncarried, Source: "sf/r", Fingerprint: "sf/r " + id, Detail: map[string]any{"card": id}}); err != nil {
			t.Fatal(err)
		}
	}
	open := func() int {
		var n int
		if err := s.PgDB().QueryRowContext(ctx, `SELECT count(*) FROM alerts WHERE kind = $1 AND verdict IS NULL`, AlertChainUncarried).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := open(); n != 2 {
		t.Fatalf("%d open rows after t-a twice and t-nocommit, want 2", n)
	}
	if err := s.ResolveChainUncarried(ctx, "sf/r", []string{"sf/r t-nocommit"}); err != nil {
		t.Fatal(err)
	}
	if n := open(); n != 1 {
		t.Fatalf("%d open rows after t-a stood no more, want t-nocommit's alone", n)
	}
	if err := s.ResolveChainUncarried(ctx, "sf/other", nil); err != nil {
		t.Fatal(err)
	}
	if n := open(); n != 1 {
		t.Fatalf("%d open rows after another repository's resolve, want it untouched", n)
	}
	if err := s.ResolveChainUncarried(ctx, "sf/r", nil); err != nil {
		t.Fatal(err)
	}
	if n := open(); n != 0 {
		t.Fatalf("%d open rows after nothing stands, want none", n)
	}
}

// A merged card reads the issue of the newest roll that carries its pull
// request and is opened, or merged while the card is merged; a failed,
// refused or skipped request, another repository's, and a done card read
// 0. The roll task's carried cards are the cards its requests list.
// Requires a disposable Postgres (FACTORYD_TEST_DATABASE_URL).
func TestRollIssueOfAMergedCard(t *testing.T) {
	ctx := context.Background()
	s := seedMergedCards(t, ctx)
	for _, r := range []struct {
		id, repo, status string
		issue            int64
	}{{"roll-old", "sf/r", "done", 1100}, {"roll-new", "sf/r", "running", 1162}} {
		if err := s.CreateTask(ctx, Task{ID: r.id, Status: r.status, BudgetEUR: 1, Repository: r.repo, Kind: "agent", Source: SourceRoll, IssueNumber: r.issue, Objective: "roll", Track: "direct"}); err != nil {
			t.Fatal(err)
		}
	}
	req := func(sha, state, task string, prs ...int64) {
		t.Helper()
		if err := s.InsertRollRequest(ctx, RollRequest{SHA: sha, Repository: "sf/r", RunID: 1, State: state, TaskID: task, PRs: prs}); err != nil {
			t.Fatal(err)
		}
	}
	issue := func(id string) int64 {
		t.Helper()
		b, ok, err := s.BoardTask(ctx, id)
		if err != nil || !ok {
			t.Fatalf("BoardTask %s = %v, %v", id, ok, err)
		}
		if (b.RollID != "") != (b.RollIssue > 0) {
			t.Fatalf("RollID %q and RollIssue %d disagree", b.RollID, b.RollIssue)
		}
		return b.RollIssue
	}
	req("s1", "merged", "roll-old", 7)
	if got := issue("t-a"); got != 1100 {
		t.Fatalf("a merged card under a merged roll: RollIssue = %d, want 1100", got)
	}
	if b, _, _ := s.BoardTask(ctx, "t-a"); b.RollID != "roll-old" {
		t.Fatalf("RollID = %q, want roll-old", b.RollID)
	}
	req("s2", "opened", "roll-new", 7, 9)
	if got := issue("t-a"); got != 1162 {
		t.Fatalf("under an opened roll too: RollIssue = %d, want the newest, 1162", got)
	}
	if got := issue("t-b"); got != 0 {
		t.Fatalf("a request not carrying pr 8 gave t-b RollIssue %d, want 0", got)
	}
	if _, err := s.PgDB().ExecContext(ctx, `UPDATE roll_requests SET state = 'failed' WHERE sha = 's2'`); err != nil {
		t.Fatal(err)
	}
	if got := issue("t-a"); got != 1100 {
		t.Fatalf("a failed request must not count: RollIssue = %d, want 1100", got)
	}
	if _, err := s.PgDB().ExecContext(ctx, `UPDATE tasks SET status = 'done' WHERE id = 't-a'`); err != nil {
		t.Fatal(err)
	}
	if got := issue("t-a"); got != 0 {
		t.Fatalf("a done card under a merged roll: RollIssue = %d, want 0", got)
	}
	if _, err := s.PgDB().ExecContext(ctx, `UPDATE roll_requests SET state = 'opened' WHERE sha = 's2'`); err != nil {
		t.Fatal(err)
	}
	if got := issue("t-a"); got != 0 {
		t.Fatalf("an opened roll must not name a done card: RollIssue = %d, want 0", got)
	}
	if b, _, _ := s.BoardTask(ctx, "t-c"); b.RollID != "" {
		t.Fatalf("t-c is in review, not merged: RollID = %q, want none", b.RollID)
	}
	carried, err := s.RollCarries(ctx, "roll-new")
	if err != nil || len(carried) != 2 || carried[0].ID != "t-a" || carried[1].ID != "t-c" {
		t.Fatalf("RollCarries = %+v, %v; want t-a and t-c", carried, err)
	}
}

// A failed card whose pull request never merged stays in the finished
// page once the chain records runs, where deployLive alone would hide it.
// Requires a disposable Postgres (FACTORYD_TEST_DATABASE_URL).
func TestFailedCardsStayInFinished(t *testing.T) {
	ctx := context.Background()
	s := seedMergedCards(t, ctx)
	now := time.Now()
	if _, err := s.PgDB().ExecContext(ctx, `UPDATE tasks SET status = 'failed', finished_at = $1 WHERE id = 't-c'`, now); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordChainRun(ctx, "sf/r", 7, "e1", 1, 0, "success"); err != nil {
		t.Fatal(err)
	}
	got, _, err := s.FinishedTasks(ctx, FinishedQuery{Repository: "sf/r", Statuses: FinalStatuses, Since: now.Add(-time.Hour)})
	if err != nil || !slices.ContainsFunc(got, func(b BoardTask) bool { return b.ID == "t-c" }) {
		t.Fatalf("FinishedTasks = %+v, %v; want the failed t-c among them", got, err)
	}
}

// The board's reads carry the task row's holds: a card of 5.00 with 4.50
// spent and one hold of 0.40 shows 0.40 held on its board row, the point
// read and the board list alike. Requires a disposable Postgres
// (FACTORYD_TEST_DATABASE_URL).
func TestBoardTaskReadNetsHolds(t *testing.T) {
	ctx := context.Background()
	s := heldStore(t)
	putHold(t, s, "t-held", 0.4, "1 hour")
	b, ok, err := s.BoardTask(ctx, "t-held")
	if err != nil || !ok {
		t.Fatalf("BoardTask = %v, %v", ok, err)
	}
	if b.HeldEUR != 0.4 || b.EnforcedSpent() != 4.9 || Cents(b.Left()) != 10 {
		t.Fatalf("held %v, enforced %v, left %v; want 0.40, 4.90 and 0.10", b.HeldEUR, b.EnforcedSpent(), b.Left())
	}
	board, err := s.BoardTasks(ctx, "sf/r")
	if err != nil || len(board) != 1 || board[0].HeldEUR != 0.4 {
		t.Fatalf("BoardTasks = %+v, %v; want t-held with 0.40 held", board, err)
	}
}

// A helper task is a step of its parent's life, never a card: the board's
// reads leave the screening, prover and old sizing tasks out and put each
// one that has not ended on its parent's Helpers, oldest first. A plan
// whose prover still runs stays in the finished page past the window, so
// the prover's ask always has its card to stand on, and a finished
// helper, as the sizing sessions' rows of before the label step are, is
// in no page. Requires a disposable Postgres (FACTORYD_TEST_DATABASE_URL).
func TestTheBoardsReadsPutHelperTasksOnTheirParent(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "factoryd"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { s.PgDB().Close() })
	if _, err := s.PgDB().ExecContext(ctx, `TRUNCATE tasks, sessions, intake_events, cases, events CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	now := time.Now()
	for _, c := range []struct {
		id, status, source, parent, track string
		created, finished                 time.Duration
	}{
		{"t-plan", "done", SourceWebhook, "", policy.TrackPlan, 40 * 24 * time.Hour, 30 * 24 * time.Hour},
		{"t-prove", "running", SourceProver, "t-plan", policy.TrackDirect, time.Hour, 0},
		{"t-c", "running", SourceWebhook, "", policy.TrackDirect, 2 * time.Hour, 0},
		{"t-size", "done", SourceSizing, "t-c", policy.TrackDirect, 110 * time.Minute, time.Minute},
		{"t-screen", "waiting-human", SourceScreening, "t-c", policy.TrackDirect, 100 * time.Minute, 0},
	} {
		tk := Task{ID: c.id, Status: c.status, BudgetEUR: 1, Repository: "sf/r", Kind: "agent", Objective: "x", Track: c.track, Source: c.source, Parent: c.parent}
		if err := s.CreateTask(ctx, tk); err != nil {
			t.Fatalf("CreateTask %s: %v", c.id, err)
		}
		var finished *time.Time
		if c.finished > 0 {
			at := now.Add(-c.finished)
			finished = &at
		}
		if _, err := s.PgDB().ExecContext(ctx, `UPDATE tasks SET created_at = $2, finished_at = $3 WHERE id = $1`, c.id, now.Add(-c.created), finished); err != nil {
			t.Fatal(err)
		}
	}
	// the screening asks: its case opens and climbs, rung 2 hands it up, and
	// its face's row carries its ask as a card's does, which its parent's
	// page reads
	screeningAsk := map[string]any{"question": "the screening ran out of sessions", "ask": "the screening ran out of sessions", "why": "it has no size yet",
		"source": "agent", "reason": "the screening used its sessions"}
	if _, err := s.Record(ctx, Event{Repository: "sf/r", TaskID: "t-screen", Kind: EventQuestionAsked, Actor: FactoryDecider, Via: ViaFactoryd, Detail: maps.Clone(screeningAsk)}); err != nil {
		t.Fatal(err)
	}
	screening, err := s.NewestAskCase(ctx, "t-screen")
	if err != nil || screening.Status != CaseOpen {
		t.Fatalf("the screening's case = %+v, %v; want it open", screening, err)
	}
	if _, err := s.AppendCaseStep(ctx, CaseStep{CaseID: screening.ID, Rung: 2, Actor: ChatUser, Outcome: StepHandedUp}); err != nil {
		t.Fatal(err)
	}
	screeningAsk["case_id"], screeningAsk["comment"] = screening.ID, 51
	if _, err := s.Record(ctx, Event{Repository: "sf/r", TaskID: "t-screen", Kind: EventQuestionAsked, Actor: FactoryDecider, Via: ViaFactoryd, Detail: screeningAsk}); err != nil {
		t.Fatal(err)
	}
	ids := func(tasks []BoardTask) []string {
		var out []string
		for _, b := range tasks {
			out = append(out, b.ID)
		}
		return out
	}
	board, err := s.BoardTasks(ctx, "sf/r")
	if err != nil || !slices.Equal(ids(board), []string{"t-c"}) || !slices.Equal(ids(board[0].Helpers), []string{"t-screen"}) {
		t.Fatalf("BoardTasks = %v, %v; want t-c alone, its screening on it", ids(board), err)
	}
	if h := board[0].Helpers[0]; h.Status != "waiting-human" || h.Source != SourceScreening || h.AskCase == 0 || h.QuestionComment != 51 ||
		h.Escalation != "the screening used its sessions" || h.Question == nil || h.Question.Ask != "the screening ran out of sessions" {
		t.Errorf("t-c's helper = %+v, ask case %d, comment %d, reason %q, question %+v; want the waiting screening with its ask",
			h.Task, h.AskCase, h.QuestionComment, h.Escalation, h.Question)
	}
	finished, _, err := s.FinishedTasks(ctx, FinishedQuery{Repository: "sf/r", Statuses: FinalStatuses, Since: now.Add(-7 * 24 * time.Hour)})
	if err != nil || !slices.Equal(ids(finished), []string{"t-plan"}) || !slices.Equal(ids(finished[0].Helpers), []string{"t-prove"}) {
		t.Fatalf("FinishedTasks = %v, %v; want the done plan alone, its running prover on it", ids(finished), err)
	}
	for id, want := range map[string]string{"t-plan": "t-prove", "t-c": "t-screen"} {
		b, ok, err := s.BoardTask(ctx, id)
		if err != nil || !ok || !slices.Equal(ids(b.Helpers), []string{want}) {
			t.Errorf("BoardTask(%s) = %v %v, helpers %v; want %s on it", id, ok, err, ids(b.Helpers), want)
		}
	}
	if _, err := s.PgDB().ExecContext(ctx, `UPDATE tasks SET status = 'done', finished_at = now() WHERE id = 't-prove'`); err != nil {
		t.Fatal(err)
	}
	if finished, _, err := s.FinishedTasks(ctx, FinishedQuery{Repository: "sf/r", Statuses: FinalStatuses, Since: now.Add(-7 * 24 * time.Hour)}); err != nil || len(finished) != 0 {
		t.Fatalf("FinishedTasks once the prover ended = %v, %v; want none: the plan ended past the window, and a helper is no card", ids(finished), err)
	}
}

// A card is closed at the human when its newest ask or settling event is
// the factory's withdrawal with a reason; its Statuses count the distinct
// statuses its task_status rows name after that row. A new ask, an answer
// or a human's withdrawal leaves the card out. Requires a disposable
// Postgres (FACTORYD_TEST_DATABASE_URL).
func TestClosedAsksNamesTheFactorysNewestClose(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "factoryd"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { s.PgDB().Close() })
	if _, err := s.PgDB().ExecContext(ctx, `TRUNCATE tasks, sessions, intake_events, cases, events CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	at := time.Date(2026, 11, 24, 7, 30, 32, 0, time.UTC)
	reason := "the month cap's count was reset at 07:30 UTC by sebastian"
	moments := factoryd.Moments{{At: at, Layout: factoryd.LayoutClock}}
	row := func(task, kind, actor string, detail map[string]any) {
		t.Helper()
		if _, err := s.Record(ctx, Event{Repository: "sf/r", TaskID: task, Kind: kind, Actor: actor, Via: ViaFactoryd, Detail: detail}); err != nil {
			t.Fatalf("Record %s %s: %v", task, kind, err)
		}
	}
	status := func(task, st, gate string) {
		row(task, EventTaskStatus, FactoryDecider, map[string]any{"status": st, "gate": gate})
	}
	withdrawn := func(task, actor string) {
		row(task, EventQuestionWithdrawn, actor, map[string]any{"reason": reason, "moments": moments})
	}
	closed := func(task string) {
		row(task, EventQuestionAsked, FactoryDecider, map[string]any{"question": "q"})
		status(task, "waiting-human", "ask")
		status(task, "in-review", "resume")
		withdrawn(task, FactoryDecider)
	}
	closed("t-a")
	status("t-a", "running", "intake")
	status("t-a", "running", "session")
	closed("t-b")
	status("t-b", "running", "intake")
	status("t-b", "in-review", "checks")
	withdrawn("t-c", FactoryDecider)
	row("t-c", EventQuestionAsked, FactoryDecider, map[string]any{"question": "q"})
	withdrawn("t-d", FactoryDecider)
	row("t-d", EventQuestionAnswered, "sebastian", map[string]any{"answer": "a"})
	withdrawn("t-e", "sebastian")

	got, err := s.ClosedAsks(ctx, []string{"t-a", "t-b", "t-c", "t-d", "t-e", "t-none"})
	if err != nil {
		t.Fatalf("ClosedAsks: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("ClosedAsks named %d cards, want t-a and t-b: %+v", len(got), got)
	}
	for id, statuses := range map[string]int{"t-a": 1, "t-b": 2} {
		c, ok := got[id]
		if !ok || c.Reason != reason || c.Statuses != statuses || len(c.Moments) != 1 || !c.Moments[0].At.Equal(at) || c.Moments[0].Layout != factoryd.LayoutClock || c.At.IsZero() {
			t.Errorf("ClosedAsks[%s] = %+v, want the reason, its moment and %d statuses", id, c, statuses)
		}
	}
	if none, err := s.ClosedAsks(ctx, nil); err != nil || len(none) != 0 {
		t.Errorf("ClosedAsks(nil) = %v, %v, want none", none, err)
	}
}
