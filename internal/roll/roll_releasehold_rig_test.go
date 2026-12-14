package roll_test

import (
	"context"
	"log"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

const (
	rkDemo   = "sf/demo-app"
	rkCode   = "sf/ai-software-factory-code"
	rkCommit = "9d9d9d9aaaaa"
	rkOther  = "sf/other"
)

// rkAt is a time of 2026-10-29.
func rkAt(h, m int) time.Time { return time.Date(2026, 10, 29, h, m, 0, 0, time.UTC) }

// rkStore is the keeper's store: the real one, with a hook per write a test
// makes fail or race.
type rkStore struct {
	*factoryd.PGStore
	mu sync.Mutex
	// createErr fails the next CreateHumanCard once.
	createErr error
	// intakeErr fails every InsertIntakeEvent while set.
	intakeErr error
	// endErr and pressErr fail the next EndReleaseHold and SetDeployNow once.
	endErr, pressErr error
	// afterRead runs after every Releases read, as a writer between a pass's
	// read and its write.
	afterRead func()
	// afterAsk runs after an ask's time landed; cancel is such a hook that
	// stops the pass.
	afterAsk func()
}

func (s *rkStore) take(e *error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	err := *e
	*e = nil
	return err
}

func (s *rkStore) CreateHumanCard(ctx context.Context, t kernel.Task, ask factoryd.HumanAsk) (kernel.Task, bool, error) {
	if err := s.take(&s.createErr); err != nil {
		return kernel.Task{}, false, err
	}
	if err := ctx.Err(); err != nil {
		return kernel.Task{}, false, err
	}
	return s.PGStore.CreateHumanCard(ctx, t, ask)
}

func (s *rkStore) InsertIntakeEvent(ctx context.Context, e factoryd.IntakeEvent) (int64, error) {
	if s.intakeErr != nil {
		return 0, s.intakeErr
	}
	return s.PGStore.InsertIntakeEvent(ctx, e)
}

func (s *rkStore) EndReleaseHold(ctx context.Context, repository string, ended kernel.Event) error {
	if err := s.take(&s.endErr); err != nil {
		return err
	}
	return s.PGStore.EndReleaseHold(ctx, repository, ended)
}

func (s *rkStore) SetDeployNow(ctx context.Context, repository, commit string, since time.Time, ended kernel.Event) error {
	if err := s.take(&s.pressErr); err != nil {
		return err
	}
	return s.PGStore.SetDeployNow(ctx, repository, commit, since, ended)
}

func (s *rkStore) Releases(ctx context.Context) ([]factoryd.Release, error) {
	rows, err := s.PGStore.Releases(ctx)
	if s.afterRead != nil {
		s.afterRead()
	}
	return rows, err
}

func (s *rkStore) PutReleaseHold(ctx context.Context, repository string, since, asked, was, wasHeld time.Time) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	landed, err := s.PGStore.PutReleaseHold(ctx, repository, since, asked, was, wasHeld)
	if landed && !asked.IsZero() && s.afterAsk != nil {
		s.afterAsk()
	}
	return landed, err
}

// rkRig is the keeper on 2026-10-29: the real store on its database, a fake
// Forgejo with demoRepo and the code repository, and a clock the test sets.
type rkRig struct {
	t    *testing.T
	s    *rkStore
	f    *forgetest.Forgejo
	k    *factoryd.ReleaseKeeper
	now  time.Time
	logs *strings.Builder
}

func newRkRig(t *testing.T) *rkRig {
	t.Helper()
	ctx := context.Background()
	pg, err := factoryd.OpenStore(ctx, schematest.DSN(t, "rollrelease"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { pg.Close() })
	if _, err := pg.DB().ExecContext(ctx, `TRUNCATE tasks, cases, case_steps, case_signals, events, intake_events, releases, projects,
		policy_versions, policy_activations, merge_queue, task_deps RESTART IDENTITY CASCADE`); err != nil {
		t.Fatal(err)
	}
	tree := policy.Tree{Projects: map[string]policy.ProjectConfig{
		"sf-demo-app": {Repository: rkDemo, Objects: policy.ObjectsFactory}, "other": {Repository: rkOther, Objects: policy.ObjectsFactory},
	}}
	if _, _, err := pg.RecordPolicy(ctx, "rk-projects", tree); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.EnsureProjectRows(ctx, []string{"sf-demo-app", "other"}); err != nil {
		t.Fatal(err)
	}
	f := forgetest.New(t)
	f.AddUser("factory-projects", "pw")
	f.AddToken("projects-tok", "factory-projects")
	for _, full := range []string{rkDemo, rkCode, rkOther} {
		f.AddRepo(full, map[string]string{"README.md": "hi\n"})
		f.Grant(full, f.BotUser, "write")
		f.Grant(full, "factory-projects", "write")
	}
	fj := &forge.Forgejo{BaseURL: f.URL, PublicURL: "https://git.example", BotUser: f.BotUser, BotPassword: f.BotPassword, ProjectsToken: "projects-tok"}
	o := objectstest.New(t)
	tl := &factoryd.Timeline{Objects: &objects.S3{Endpoint: o.URL, Region: o.Region, Bucket: o.Bucket, AccessKey: o.AccessKey, SecretKey: o.SecretKey, HTTP: o.Client()}, Store: pg, Events: pg}
	own, _ := kernel.SplitRepo(rkCode)
	r := &rkRig{t: t, s: &rkStore{PGStore: pg}, f: f, now: rkAt(11, 0), logs: &strings.Builder{}}
	r.k = &factoryd.ReleaseKeeper{Store: r.s, Forgejo: fj, Timeline: tl, Own: own, Now: func() time.Time { return r.now }}
	old := log.Writer()
	log.SetOutput(r.logs)
	t.Cleanup(func() { log.SetOutput(old) })
	return r
}

// demoPlan records that demoRepo's CI asked /release at 09:00 and opens plan
// t-plan (#12) on its main: t-a merged at 10:00, t-b failed (#45), t-c
// queued (#46), t-d done at 10:30, t-e closed (#48).
func (r *rkRig) demoPlan() {
	r.t.Helper()
	r.asked(rkDemo, rkAt(9, 0))
	r.task(kernel.Task{ID: "t-plan", IssueNumber: 12, Repository: rkDemo, Track: policy.TrackPlan, Status: "running"})
	child := func(id, status string, issue int64, commit string, finished *time.Time) {
		r.task(kernel.Task{ID: id, Source: factoryd.SourcePlan, Parent: "t-plan", PlanKey: id, Repository: rkDemo, Status: status,
			IssueNumber: issue, MergeCommit: commit, FinishedAt: finished})
	}
	ten, tenThirty := rkAt(10, 0), rkAt(10, 30)
	child("t-a", "merged", 43, "m1", &ten)
	child("t-b", "failed", 45, "", nil)
	child("t-c", "queued", 46, "", nil)
	child("t-d", "done", 47, "m2", &tenThirty)
	child("t-e", "closed", 48, "", nil)
}

func (r *rkRig) asked(repository string, at time.Time) {
	r.t.Helper()
	if err := r.s.RecordReleaseAsk(context.Background(), repository, "c0c0c0c", false, at); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rkRig) task(task kernel.Task) {
	r.t.Helper()
	if task.Status == "" {
		task.Status = "queued"
	}
	if task.Kind != "human" && task.Track == "" {
		task.Track = policy.TrackDirect
	}
	if err := r.s.CreateTask(context.Background(), task); err != nil {
		r.t.Fatalf("CreateTask %s: %v", task.ID, err)
	}
	if _, err := r.s.DB().Exec(`UPDATE tasks SET merge_commit = $2, finished_at = COALESCE($3, finished_at) WHERE id = $1`, task.ID, task.MergeCommit, task.FinishedAt); err != nil {
		r.t.Fatal(err)
	}
}

// openPlan opens plan id (issue) on repository's main: its one child merged
// at merged.
func (r *rkRig) openPlan(repository, id string, issue int64, merged time.Time) {
	r.t.Helper()
	r.task(kernel.Task{ID: id, IssueNumber: issue, Repository: repository, Track: policy.TrackPlan, Status: "running"})
	r.task(kernel.Task{ID: id + "-1", Source: factoryd.SourcePlan, Parent: id, PlanKey: "a", Repository: repository, Status: "merged",
		MergeCommit: "a1a1", FinishedAt: &merged})
}

// closePlan ends plan id's hold on main at at.
func (r *rkRig) closePlan(repository, id string, at time.Time) {
	r.t.Helper()
	if _, err := r.s.Record(context.Background(), kernel.Event{Repository: repository, TaskID: id, Kind: factoryd.EventPlanClosed, Actor: "sebastian", At: at}); err != nil {
		r.t.Fatal(err)
	}
}

// fix is a merged fixing card of demoRepo.
func (r *rkRig) fix(id, source string, issue int64, merged time.Time) {
	r.t.Helper()
	r.task(kernel.Task{ID: id, Source: source, IssueNumber: issue, Repository: rkDemo, Status: "merged", MergeCommit: "f" + id, FinishedAt: &merged})
}

func (r *rkRig) at(h, m int) { r.now = rkAt(h, m) }

func (r *rkRig) pass() {
	r.t.Helper()
	if err := r.k.Pass(context.Background()); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rkRig) row(repository string) factoryd.Release {
	r.t.Helper()
	row, err := r.s.Release(context.Background(), repository)
	if err != nil {
		r.t.Fatal(err)
	}
	return row
}

// asks are the hold's asks the keeper filed, oldest first: each ask card's
// question_asked row.
func (r *rkRig) asks(repository string) []kernel.Event {
	r.t.Helper()
	evs, err := r.s.ProjectEvents(context.Background(), repository, 0, 500)
	if err != nil {
		r.t.Fatal(err)
	}
	var out []kernel.Event
	for _, e := range evs {
		if e.Kind == factoryd.EventQuestionAsked && e.Detail["source"] == factoryd.SourceProductionHeld {
			out = append(out, e)
		}
	}
	slices.Reverse(out)
	return out
}

// released are repository's production_released facts, oldest first.
func (r *rkRig) released(repository string) []kernel.Event {
	r.t.Helper()
	evs, err := r.s.ProjectEvents(context.Background(), repository, 0, 500)
	if err != nil {
		r.t.Fatal(err)
	}
	var out []kernel.Event
	for _, e := range evs {
		if e.Kind == factoryd.EventProductionReleased {
			out = append(out, e)
		}
	}
	slices.Reverse(out)
	return out
}

// card is repository's newest ask card and the question its newest
// question_asked row carries.
func (r *rkRig) card(repository string) (kernel.Task, factoryd.HumanQuestion) {
	r.t.Helper()
	card, ok, err := r.s.ChainCard(context.Background(), repository, factoryd.SourceProductionHeld)
	if err != nil || !ok {
		r.t.Fatalf("no ask card: %v", err)
	}
	asks := r.asks(repository)
	if len(asks) == 0 {
		r.t.Fatalf("ask card %s has no recorded question", card.ID)
	}
	d := asks[len(asks)-1].Detail
	q := factoryd.HumanQuestion{Choices: factoryd.AskOffers(d), Moments: factoryd.MomentsOf(d)}
	q.Ask, _ = d["ask"].(string)
	q.Why, _ = d["why"].(string)
	q.Info, _ = d["info"].(string)
	q.Happened, _ = d["happened"].(string)
	q.Waits, _ = d["waits"].(string)
	return card, q
}

func (r *rkRig) hasCard(repository string) bool {
	_, ok, err := r.s.ChainCard(context.Background(), repository, factoryd.SourceProductionHeld)
	if err != nil {
		r.t.Fatal(err)
	}
	return ok
}

// face gives the ask card the issue its face is filed as: a standing ask
// that has one hears of each fix there. It answers the issue's number.
func (r *rkRig) face(repository string) int64 {
	r.t.Helper()
	card, _ := r.card(repository)
	is := r.f.AddIssue(repository, r.f.BotUser, "Production is held", "body")
	if _, err := r.s.DB().Exec(`UPDATE tasks SET issue_number = $2, status = 'waiting-human' WHERE id = $1`, card.ID, is.Number); err != nil {
		r.t.Fatal(err)
	}
	return is.Number
}

// standingAsk is an ask card of repository with its issue open, as the
// hold's face leaves it, created at created.
func (r *rkRig) standingAsk(repository string, created time.Time) int64 {
	r.t.Helper()
	is := r.f.AddIssue(repository, r.f.BotUser, "Production is held", "body")
	r.task(kernel.Task{ID: "t-ask", Kind: "human", Source: factoryd.SourceProductionHeld, Status: "waiting-human", Repository: repository, IssueNumber: is.Number})
	if _, err := r.s.DB().Exec(`UPDATE tasks SET created_at = $1 WHERE id = 't-ask'`, created); err != nil {
		r.t.Fatal(err)
	}
	return is.Number
}

// issueState is the state of issue n of repository in Forgejo and the
// bodies of its comments.
func (r *rkRig) issueState(repository string, n int64) (state string, comments []string) {
	r.t.Helper()
	is := r.f.Issue(repository, n)
	r.f.Edit(func() {
		state = is.State
		for _, c := range is.Comments {
			comments = append(comments, c.Body)
		}
	})
	return state, comments
}

// pushRun is a push run of main.
func (r *rkRig) pushRun(repository string, id int64, commit, status string, jobs ...forgetest.Job) {
	r.t.Helper()
	r.f.AddRun(repository, forgetest.Run{ID: id, CommitSHA: commit, PrettyRef: "main", Event: "push", TriggerEvent: "push", Status: status}, jobs...)
}

func rkJobs(run int64) []forgetest.Job {
	return []forgetest.Job{
		{ID: run*10 + 1, Name: "checks", Status: "success", Attempt: 1},
		{ID: run*10 + 2, Name: "promote", Status: "success", Attempt: 1},
	}
}

// reruns are the ids of the jobs of repository the fake re-ran.
func (r *rkRig) reruns(repository string) []int64 {
	r.t.Helper()
	var out []int64
	repo := r.f.Repo(repository)
	r.f.Edit(func() {
		for _, run := range repo.Actions.Runs {
			for _, j := range run.Jobs {
				if j.Reruns > 0 {
					out = append(out, j.ID)
				}
			}
		}
	})
	return out
}

// refuse makes Forgejo answer status to the requests of pattern.
func (r *rkRig) refuse(pattern string, status int) {
	r.f.Fail(pattern, status, `{"message":"refused"}`)
}

// endedHold is a hold of demoRepo since 10:00 whose plan closed: its promote
// job told held at told, ask standing on its issue, at 18:00. Run 21 and run
// 22 have the jobs checks and promote. It answers the ask's issue.
func (r *rkRig) endedHold(told string) int64 {
	r.t.Helper()
	ctx := context.Background()
	r.demoPlan()
	if told != "" {
		if err := r.s.RecordReleaseAsk(ctx, rkDemo, told, true, rkAt(9, 0)); err != nil {
			r.t.Fatal(err)
		}
	}
	if _, err := r.s.PutReleaseHold(ctx, rkDemo, rkAt(10, 0), time.Time{}, time.Time{}, time.Time{}); err != nil {
		r.t.Fatal(err)
	}
	n := r.standingAsk(rkDemo, rkAt(10, 0))
	r.closePlan(rkDemo, "t-plan", rkAt(11, 30))
	r.at(18, 0)
	return n
}

// rkSame compares two release rows by their instants, whatever zone the
// database gave them.
func rkSame(a, b factoryd.Release) bool {
	return a.Repository == b.Repository && a.AsksAt.Equal(b.AsksAt) && a.HeldSince.Equal(b.HeldSince) && a.AskedAt.Equal(b.AskedAt) &&
		a.ToldHeld == b.ToldHeld && a.DeployNow == b.DeployNow
}

// closeCard ends card id as closed at at.
func (r *rkRig) closeCard(id string, at time.Time) {
	r.t.Helper()
	if _, err := r.s.DB().Exec(`UPDATE tasks SET status = 'closed', finished_at = $2 WHERE id = $1`, id, at); err != nil {
		r.t.Fatal(err)
	}
}

const (
	rkHoldTitle = "Deploys of sf-demo-app to production wait for an open plan. How should they go on?"
	rkInfoTail  = "Not now keeps production held, and this card waits for your answer. Deploy now sends main as it is to production, half-built plans included. " +
		"Replan on top plans the rest again on top of what is merged. Take it off main and replan reverts the plan's merged cards first, so production goes ahead without them."
	rkWhy      = "While a plan is open on main, no merge goes to production, so a half-built feature never goes live."
	rkSince    = "Merged is not live: while a plan is open on main, no merge of sf-demo-app goes to production. Production has waited since 2026-10-29 10:00 UTC."
	rkPlanLine = "- plan #12: 2 of 4 cards merged; waits on #45 (failed), #46 (queued)."
)

// closedAsk is a hold ask of demoRepo that closed at closed.
func (r *rkRig) closedAsk(id string, asked, closed time.Time) {
	r.t.Helper()
	r.task(kernel.Task{ID: id, Kind: "human", Source: factoryd.SourceProductionHeld, Status: "closed", Repository: rkDemo, FinishedAt: &closed})
	if _, err := r.s.DB().Exec(`UPDATE tasks SET created_at = $2 WHERE id = $1`, id, asked); err != nil {
		r.t.Fatal(err)
	}
}

// factoryCloses are the words of factoryd's closes of card id that had no
// issue.
func (r *rkRig) factoryCloses(id string) []string {
	r.t.Helper()
	rows, err := r.s.IntakeEvents(context.Background(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, e := range rows {
		if e.Kind == factoryd.IntakeFactoryClosed && e.CommentID == 0 {
			out = append(out, e.Body)
		}
	}
	return out
}

// taskOf reads card id.
func (r *rkRig) taskOf(id string) kernel.Task {
	r.t.Helper()
	t, ok, err := r.s.Task(context.Background(), id)
	if err != nil || !ok {
		r.t.Fatalf("task %s: %v, found %v", id, err, ok)
	}
	return t
}

// rkEventIs compares the fact an event states: its place, kind, who, when
// and detail, not the row's id.
func rkEventIs(got, want kernel.Event) bool {
	return got.At.Equal(want.At) && got.Repository == want.Repository && got.Kind == want.Kind && got.Actor == want.Actor && got.Via == want.Via && reflect.DeepEqual(got.Detail, want.Detail)
}

// reopenPlan takes back the close of plan id.
func (r *rkRig) reopenPlan(id string) {
	r.t.Helper()
	if _, err := r.s.DB().Exec(`DELETE FROM events WHERE task_id = $1 AND kind = 'plan_closed'`, id); err != nil {
		r.t.Fatal(err)
	}
}

// withdrawn are the question_withdrawn rows of card id and the withdrawn
// cases of it, as their reasons.
func (r *rkRig) withdrawn(id string) (rows []kernel.Event, reasons []string) {
	r.t.Helper()
	ctx := context.Background()
	rows, err := r.s.TaskEventsOfKind(ctx, id, factoryd.EventQuestionWithdrawn, 100)
	if err != nil {
		r.t.Fatal(err)
	}
	cases, err := r.s.CasesOf(ctx, id)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, c := range cases {
		if c.Status == factoryd.CaseWithdrawn && c.Resolution != nil {
			reasons = append(reasons, c.Resolution.Reason)
		}
	}
	return rows, reasons
}

// openCase opens a case on card id, as the filed ask has.
func (r *rkRig) openCase(id string) {
	r.t.Helper()
	if _, _, err := r.s.OpenCase(context.Background(), factoryd.Case{TaskID: id, Repository: rkDemo, Kind: factoryd.CaseOther, StateKey: "k", Problem: "Production is held."}); err != nil {
		r.t.Fatal(err)
	}
}

// refuseFacts makes the database refuse every production_released row, as a
// store that fails the fact's write; allowFacts takes it back.
func (r *rkRig) refuseFacts() {
	r.t.Helper()
	for _, q := range []string{
		`CREATE OR REPLACE FUNCTION rk_refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused production_released'; END $$`,
		`DROP TRIGGER IF EXISTS rk_refuse ON events`,
		`CREATE TRIGGER rk_refuse BEFORE INSERT ON events FOR EACH ROW WHEN (NEW.kind = 'production_released') EXECUTE FUNCTION rk_refuse()`,
	} {
		if _, err := r.s.DB().Exec(q); err != nil {
			r.t.Fatal(err)
		}
	}
	r.t.Cleanup(r.allowFacts)
}

func (r *rkRig) allowFacts() {
	if _, err := r.s.DB().Exec(`DROP TRIGGER IF EXISTS rk_refuse ON events`); err != nil {
		r.t.Error(err)
	}
}
