package freeze_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/freeze"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

const (
	capRepo = "sf/ai-software-factory-infra"
	// capPolicy is a policy.yaml whose month_eur is on line 7.
	capPolicy = "# yaml-language-server: $schema=schema/policy.schema.json\nversion: 1\n\nbudget:\n  task_default_eur: 2\n  day_eur: 20\n  month_eur: 50\n"
	// capRefusal is what the gateway records for a call it refused at the month cap.
	capRefusal = "the month cap budget.month_eur is reached: spent 49.98 EUR of 50.00 EUR"
)

// failingBook is the store of an alarm whose next fail filings of a card fail on the task row.
type failingBook struct {
	*freeze.Store
	fail    int
	webhook bool
}

var errCapFail = errors.New("the task row failed")

// TransitionTask is the store's, after the webhook of the card's close, when webhook is set, has ended the card first.
func (b *failingBook) TransitionTask(ctx context.Context, id string, from []string, to string) error {
	if b.webhook {
		if err := b.Store.TransitionTask(ctx, id, from, to); err != nil {
			return err
		}
	}
	return b.Store.TransitionTask(ctx, id, from, to)
}

func (b *failingBook) CreateHumanCard(ctx context.Context, t kernel.Task, a cases.HumanAsk) (kernel.Task, bool, error) {
	if b.fail > 0 {
		b.fail--
		return kernel.Task{}, false, errCapFail
	}
	return b.Store.CreateHumanCard(ctx, t, a)
}

// monthRig is a month alarm over a Postgres store and a fake Forgejo that holds the policy file
// at commit sha, in the current UTC month, whose start is start and whose name is month.
type monthRig struct {
	t     *testing.T
	s     *factoryd.PGStore
	book  *failingBook
	f     *forgetest.Forgejo
	fault *faulty
	alarm *freeze.MonthAlarm
	sha   string
	month string
	start time.Time
}

// newMonthRig is a rig under a month cap of limit, its policy version 4 active since before the month began.
func newMonthRig(t *testing.T, limit float64) *monthRig {
	t.Helper()
	s := factorydtest.Store(t, "freeze")
	f, _ := newForge(t, capRepo)
	fault, fj := withFaults(t, f)
	f.AddToken("cfg-tok", f.BotUser)
	sha := f.Commit(capRepo, "main", "policy", map[string]string{"factory/policy.yaml": capPolicy})
	now := time.Now().UTC()
	start := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	repo := kernel.Repo{Owner: "sf", Name: "ai-software-factory-infra"}
	book := &failingBook{Store: &freeze.Store{PGStore: s}}
	r := &monthRig{t: t, s: s, book: book, f: f, fault: fault, sha: sha, month: start.Format("2006-01"), start: start}
	r.alarm = &freeze.MonthAlarm{Store: book, Forgejo: fj, Repo: repo, Dir: "factory",
		Config:   &forge.ConfigTree{Forgejo: fj, Token: "cfg-tok", Repo: repo, Branch: "main", Dir: "factory"},
		Timeline: timeline(t, s)}
	r.version(4, limit, start.Add(-time.Hour))
	return r
}

// version makes policy version id, whose month cap is limit and which activated at activated, the one in force.
func (r *monthRig) version(id int64, limit float64, activated time.Time) {
	r.alarm.Current = func() policy.Version {
		return policy.Version{ID: id, Commit: r.sha, ActivatedAt: activated,
			Tree: policy.Tree{Document: policy.Document{Budget: policy.Budget{MonthEUR: limit}}}}
	}
}

// spend books eur on the ledger at time at.
func (r *monthRig) spend(eur float64, at time.Time) {
	r.t.Helper()
	exec(r.t, r.s, `INSERT INTO ledger (task_id, kind, eur, created_at, day) VALUES ('spender', 'model', $1, $2, ($2::timestamptz AT TIME ZONE 'UTC')::date)`, eur, at)
}

// call stores the gateway's audit row of a model call decided decision at time at.
func (r *monthRig) call(decision, reason, alias string, at time.Time) {
	r.t.Helper()
	exec(r.t, r.s, `INSERT INTO audit (ts, task_id, decision, reason, model_alias) VALUES ($1, 'caller', $2, $3, $4)`, at, decision, reason, alias)
}

// refuse stores the gateway's refusal of a call at the month cap at time at.
func (r *monthRig) refuse(reason string, at time.Time) {
	r.t.Helper()
	r.call(policy.RefusedMonthCap, reason, "small", at)
}

// check runs one pass of the alarm and returns its error.
func (r *monthRig) check() error {
	r.t.Helper()
	return r.alarm.Check(context.Background())
}

// mustCheck runs one pass of the alarm and fails on its error.
func (r *monthRig) mustCheck() {
	r.t.Helper()
	if err := r.check(); err != nil {
		r.t.Fatal(err)
	}
}

// alerts are the fingerprints of the month alerts, oldest first.
func (r *monthRig) alerts() []string {
	r.t.Helper()
	rows, err := r.s.DB().QueryContext(context.Background(), `SELECT fingerprint FROM alerts WHERE kind = $1 ORDER BY id`, alerts.AlertMonthCap)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var fp string
		if err := rows.Scan(&fp); err != nil {
			r.t.Fatal(err)
		}
		out = append(out, fp)
	}
	return out
}

// card is the card of the alert with fingerprint fp.
func (r *monthRig) card(fp string) kernel.Task {
	r.t.Helper()
	a, ok, err := r.s.AlertByFingerprint(context.Background(), alerts.AlertMonthCap, fp)
	if err != nil || !ok || a.TaskID == "" {
		r.t.Fatalf("alert %s: %+v, found %v, %v: no card", fp, a, ok, err)
	}
	return task(r.t, r.s, a.TaskID)
}

// wantAlerts fails unless the alerts are exactly the fingerprints want, in order.
func (r *monthRig) wantAlerts(want ...string) {
	r.t.Helper()
	if got := r.alerts(); !slices.Equal(got, want) {
		r.t.Fatalf("alerts = %v, want %v", got, want)
	}
}

// issueCount is how many issues the cap's repository holds.
func (r *monthRig) issueCount() int { return issues(r.f, capRepo) }

// issueText is the title and the body of issue n of the cap's repository.
func (r *monthRig) issueText(n int64) string {
	is := r.f.Issue(capRepo, n)
	return is.Title + "\n\n" + is.Body
}
