package digest_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

// world is a runner on its own Postgres database, an object store and a Forgejo
// that holds no repository, so the fork of a card holds no branch.
type world struct {
	t        *testing.T
	pg       *factoryd.PGStore
	store    *objectstest.Store
	objects  *objects.S3
	fj       *forgetest.Forgejo
	f        *forge.Forgejo
	tree     policy.Tree
	v        policy.Version
	r        *factoryd.Runner
	tl       *factoryd.Timeline
	recorded int
}

var (
	sharedOnce  sync.Once
	sharedStore *factoryd.PGStore
	sharedErr   error
)

// newStore is the package's one Postgres database, emptied: its tables are truncated, its migrations
// stay. A test that changes the schema restores it in a cleanup.
func newStore(t *testing.T) *factoryd.PGStore {
	t.Helper()
	sharedOnce.Do(func() {
		sharedStore, sharedErr = factoryd.OpenStore(context.Background(), schematest.DSN(t, "digest"))
	})
	if sharedErr != nil {
		t.Fatal(sharedErr)
	}
	s := sharedStore
	// only a table that holds a row is truncated: truncating all 74 costs 50 ms
	exec(t, s, `DO $$ DECLARE r record; filled boolean; BEGIN
		FOR r IN SELECT tablename FROM pg_tables WHERE schemaname = 'public' AND tablename NOT LIKE '%migration%' LOOP
			EXECUTE format('SELECT EXISTS (SELECT 1 FROM %I)', r.tablename) INTO filled;
			IF filled THEN EXECUTE format('TRUNCATE %I RESTART IDENTITY CASCADE', r.tablename); END IF;
		END LOOP; END $$`)
	return s
}

func exec(t *testing.T, s *factoryd.PGStore, q string, args ...any) {
	t.Helper()
	if _, err := s.DB().ExecContext(t.Context(), q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// newWorld builds the world on the testdata tree with project app on sf/app;
// change edits the tree before its first record.
func newWorld(t *testing.T, change func(*policy.Tree)) *world {
	t.Helper()
	w := &world{t: t, pg: newStore(t), store: objectstest.New(t), fj: forgetest.New(t)}
	w.objects = &objects.S3{Endpoint: w.store.URL, Region: w.store.Region, Bucket: w.store.Bucket, AccessKey: w.store.AccessKey, SecretKey: w.store.SecretKey}
	w.f = &forge.Forgejo{BaseURL: w.fj.URL, PublicURL: "https://git.example", BotUser: w.fj.BotUser, BotPassword: w.fj.BotPassword}
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	if w.tree, err = policy.ParseTree(files); err != nil {
		t.Fatal(err)
	}
	w.tree.Projects = map[string]policy.ProjectConfig{"app": {Repository: "sf/app", Objects: policy.ObjectsFactory}}
	w.tree.Document.Budget.TaskDefaultEUR, w.tree.Document.Budget.PlanEUR = 5, 5
	if change != nil {
		change(&w.tree)
	}
	w.record()
	if w.r, err = factoryd.NewRunner(w.runnerConfig(), w.pg, nil, w.f, nil, w.objects, &factoryd.SupervisorModel{}); err != nil {
		t.Fatal(err)
	}
	w.tl = &factoryd.Timeline{Objects: w.objects, Events: w.pg, Store: w.pg}
	return w
}

// runnerConfig is the runner's configuration on the world's policy; it starts no workflow.
func (w *world) runnerConfig() factoryd.RunnerConfig {
	return factoryd.RunnerConfig{
		AgentNamespacePrefix: "factory-agents-",
		WorkerImage:          "reg/worker@sha256:abc",
		SandboxBaseImage:     "reg/sandbox-base@sha256:bcd",
		RegistryHost:         "store.test",
		GatewayURL:           "http://factory-gateway.factory.svc.cluster.local:8081",
		GitBaseURL:           "http://forgejo-http.forgejo.svc.cluster.local:3000",
		Models:               factoryd.ModelLadder{Start: "factory/small", Stronger: "factory/big"},
		AnswerTokens:         8192,
		HeadroomTokens:       16384,
		EgressCanary:         "example.com:443",
		EgressDirectIP:       "192.0.2.7:443",
		Supervisor:           factoryd.SupervisorConfig{RepetitionEvents: 24},
		Leases:               noLeases{},
		Gates:                &factoryd.GateWatch{},
		Policy:               func() policy.Version { return w.v },
		PolicyVersion:        func(context.Context, int64) (policy.Version, bool, error) { return w.v, true, nil },
		Workflows:            noWorkflows{},
		LastFailure:          func(context.Context, string, string) (string, error) { return "", nil },
	}
}

// record puts the world's tree in force.
func (w *world) record() {
	w.t.Helper()
	w.recorded++
	v, _, err := w.pg.RecordPolicy(w.t.Context(), fmt.Sprintf("digest-%d", w.recorded), w.tree)
	if err != nil {
		w.t.Fatal(err)
	}
	w.v = v
}

// setTree changes the policy in force.
func (w *world) setTree(change func(*policy.Tree)) {
	w.t.Helper()
	change(&w.tree)
	w.record()
}

// cardID is the card every digest test reads, filed by a webhook on sf/app.
const cardID = "t1410"

// digestStart is the minute 0 of a test's card; the clock of the runner is the real one,
// so a test places the card's life before now: newDigest stands the clock at a minute.
type digestWorld struct {
	*world
	start time.Time
}

// bareDigest is a world whose clock stands now minutes after minute 0 of the card, with no card yet.
func bareDigest(t *testing.T, now int) *digestWorld {
	t.Helper()
	return &digestWorld{world: newWorld(t, nil), start: time.Now().UTC().Truncate(time.Minute).Add(-time.Duration(now) * time.Minute)}
}

// newDigest is a bareDigest with card t1410, medium, budget 5, running, filed at minute 0 by a
// webhook; change edits the card before it is stored.
func newDigest(t *testing.T, now int, change func(*kernel.Task)) *digestWorld {
	g := bareDigest(t, now)
	g.card(change)
	return g
}

// card stores card t1410; its parent and dependencies must exist before.
func (g *digestWorld) card(change func(*kernel.Task)) {
	g.t.Helper()
	card := kernel.Task{ID: cardID, Kind: "agent", Repository: "sf/app", IssueNumber: 1410, Source: "webhook", Status: "running", Track: policy.TrackDirect,
		BudgetEUR: 5, CreatedAt: g.start}
	if change != nil {
		change(&card)
	}
	g.task(card)
}

// at is m minutes into the card's life.
func (g *digestWorld) at(m int) time.Time { return g.start.Add(time.Duration(m) * time.Minute) }

// line appends a line of step to the card's timeline, as the timeline's writer does, at minute m.
func (g *digestWorld) line(m int, step string, detail map[string]any) {
	g.t.Helper()
	g.lineOf(cardID, g.at(m), step, detail)
}

// lineOf appends a timeline line of step to card id's timeline at time at.
func (g *world) lineOf(id string, at time.Time, step string, detail map[string]any) {
	g.t.Helper()
	entry := map[string]any{}
	maps.Copy(entry, detail)
	entry["time"] = at
	entry["step"] = step
	b, err := json.Marshal(entry)
	if err != nil {
		g.t.Fatal(err)
	}
	key := "sessions/" + id + "/timeline.jsonl"
	prev, _ := g.store.Object(key)
	g.store.Put(key, append(append(prev, b...), '\n'))
}

// event records an event of the card at minute m, as the store's writer does.
func (g *digestWorld) event(m int, kind, actor string, detail map[string]any) {
	g.t.Helper()
	if _, err := g.pg.Record(g.t.Context(), kernel.Event{At: g.at(m), Repository: "sf/app", TaskID: cardID, IssueNumber: 1410, Kind: kind, Actor: actor, Detail: detail}); err != nil {
		g.t.Fatal(err)
	}
}

// session writes a session of attempt on model small from minute from to minute to, ended with outcome.
func (g *digestWorld) session(from, to, attempt int, outcome string) string {
	g.t.Helper()
	id := fmt.Sprintf("s-%d-%d", attempt, from)
	g.line(from, "session_start", map[string]any{"session": id, "model": "factory/small", "attempt": attempt})
	g.line(to, "session_end", map[string]any{"session": id, "model": "factory/small", "attempt": attempt, "outcome": outcome,
		"summary": "done", "started": g.at(from).Format(time.RFC3339)})
	return id
}

// spend is a gateway call of the card at time at that cost eur.
func (g *digestWorld) spend(at time.Time, eur float64) {
	g.t.Helper()
	exec(g.t, g.pg, `INSERT INTO audit (ts, task_id, decision, reason, model_alias, call_cost_eur, spend_eur) VALUES ($1, $2, 'allowed', '', 'small', $3, $3)`, at, cardID, eur)
}

// digest reads the card's digest.
func (g *digestWorld) digest() factoryd.CardDigest {
	g.t.Helper()
	d, err := g.r.CardDigest(g.t.Context(), cardID)
	if err != nil {
		g.t.Fatalf("CardDigest: %v", err)
	}
	return d
}

type noLeases struct{}

func (noLeases) LiveAddresses(context.Context) (map[string][]string, error) { return nil, nil }

func (noLeases) ClaimCommissioned(context.Context) ([]cloudres.Commissioned, error) { return nil, nil }

type noWorkflows struct{ factoryd.Workflows }

// task stores card t as it is, with the status, gate and spend it names.
func (w *world) task(t kernel.Task) {
	w.t.Helper()
	status, gate, spent := t.Status, t.Gate, t.SpentEUR
	if t.Kind == "agent" && t.Track == "" {
		t.Track = policy.TrackDirect
	}
	if err := w.pg.CreateTask(w.t.Context(), t); err != nil {
		w.t.Fatal(err)
	}
	exec(w.t, w.pg, `UPDATE tasks SET status = $2, gate = $3, spent_eur = $4 WHERE id = $1`, t.ID, status, gate, spent)
}

// caseRow stores case c as the ladder's tables hold it and answers its id; ID is the store's.
func (w *world) caseRow(c factoryd.Case) int64 {
	w.t.Helper()
	var id int64
	money, facts := []byte(nil), []byte("{}")
	if c.Money != nil {
		money = mustJSON(c.Money)
	}
	if c.Facts != nil {
		facts = mustJSON(c.Facts)
	}
	var resolution []byte
	if c.Resolution != nil {
		resolution = mustJSON(c.Resolution)
	}
	err := w.pg.DB().QueryRowContext(w.t.Context(), `INSERT INTO cases (task_id, repository, kind, state_key, status, problem, facts, money, opened_at, resolved_at, resolution)
		VALUES ($1, 'sf/app', $2, $3, $4, $5, $6, $7, COALESCE($8, now()), $9, $10) RETURNING id`,
		c.TaskID, c.Kind, c.StateKey, c.Status, c.Problem, facts, money, nullTime(c.OpenedAt), c.ResolvedAt, resolution).Scan(&id)
	if err != nil {
		w.t.Fatal(err)
	}
	return id
}

// caseStep stores step st of its case.
func (w *world) caseStep(st factoryd.CaseStep) int64 {
	w.t.Helper()
	var id int64
	read, did := []byte("[]"), []byte("[]")
	if st.Read != nil {
		read = mustJSON(st.Read)
	}
	if st.Did != nil {
		did = mustJSON(st.Did)
	}
	outcome := st.Outcome
	if outcome == "" {
		outcome = factoryd.StepInProgress
	}
	err := w.pg.DB().QueryRowContext(w.t.Context(), `INSERT INTO case_steps (case_id, rung, actor, started_at, ended_at, read, found, did, decision, grounds, cost_eur, outcome, due_at, comment_id)
		VALUES ($1, $2, $3, COALESCE($4, now()), $5, $6, $7, $8, $9, $10, $11, $12, $13, $14) RETURNING id`,
		st.CaseID, st.Rung, st.Actor, nullTime(st.StartedAt), st.EndedAt, read, st.Found, did, st.Decision, st.Grounds, st.CostEUR, outcome, st.DueAt, st.CommentID).Scan(&id)
	if err != nil {
		w.t.Fatal(err)
	}
	return id
}

func nullTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}

// depends makes card id depend on the cards on.
func (w *world) depends(id string, on ...string) {
	w.t.Helper()
	for _, o := range on {
		exec(w.t, w.pg, `INSERT INTO task_deps (task_id, depends_on) VALUES ($1, $2)`, id, o)
	}
}
