package policy

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Schema is shared by factoryd and the gateway: both apply it on boot, so
// whichever starts first on an empty database finds the tables.
//
//go:embed schema.sql
var schema string

// Ledger kinds.
const (
	KindModel      = "model"
	KindTool       = "tool"
	KindResource   = "resource"
	KindSettlement = "settlement"
	// KindStanding is a standing resource's accrual, booked to its project
	// (cloudres.StandingLedgerTask), outside any task and day headroom.
	KindStanding = "standing"
)

// Version is the configuration tree at one commit of the infra
// repository's main, immutable once written. ActivatedAt is when it last
// became the version in force.
type Version struct {
	ID     int64  `json:"id"`
	Commit string `json:"commit"`
	Tree
	LoadedAt    time.Time `json:"loaded_at"`
	ActivatedAt time.Time `json:"activated_at"`
}

// Migrate applies the schema as one statement batch: one implicit
// transaction under an advisory lock, so two binaries booting at once do
// not race on it.
func Migrate(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("migrate policy schema: %w", err)
	}
	return nil
}

// Record stores tree under its commit unless that commit is known already,
// and activates it unless it is in force already. inserted is false when
// the commit was loaded before.
func Record(ctx context.Context, db *sql.DB, commit string, tree Tree) (v Version, inserted bool, err error) {
	body, err := json.Marshal(tree)
	if err != nil {
		return Version{}, false, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Version{}, false, err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after Commit; on an earlier error the tx is abandoned anyway
	if _, err := tx.ExecContext(ctx, `LOCK TABLE policy_activations IN EXCLUSIVE MODE`); err != nil {
		return Version{}, false, err
	}
	err = tx.QueryRowContext(ctx,
		`INSERT INTO policy_versions (commit_sha, document) VALUES ($1, $2::jsonb)
		 ON CONFLICT (commit_sha) DO NOTHING RETURNING id`, commit, body).Scan(&v.ID)
	inserted = err == nil
	if errors.Is(err, sql.ErrNoRows) {
		err = tx.QueryRowContext(ctx, `SELECT id FROM policy_versions WHERE commit_sha = $1`, commit).Scan(&v.ID)
	}
	if err != nil {
		return Version{}, false, err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO policy_activations (version_id)
		 SELECT $1 WHERE $1 IS DISTINCT FROM (SELECT version_id FROM policy_activations ORDER BY id DESC LIMIT 1)`,
		v.ID); err != nil {
		return Version{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return Version{}, false, err
	}
	v, _, err = Current(ctx, db)
	return v, inserted, err
}

// Current is the version in force, the latest activation; false when none
// was loaded yet.
func Current(ctx context.Context, db *sql.DB) (Version, bool, error) {
	return scanVersion(db.QueryRowContext(ctx,
		`SELECT v.id, v.commit_sha, v.document, v.loaded_at, a.activated_at
		 FROM policy_activations a JOIN policy_versions v ON v.id = a.version_id
		 ORDER BY a.id DESC LIMIT 1`))
}

// VersionByID is version id, the one a task pinned; ActivatedAt is its
// latest activation. false when there is none.
func VersionByID(ctx context.Context, db *sql.DB, id int64) (Version, bool, error) {
	return scanVersion(db.QueryRowContext(ctx,
		`SELECT v.id, v.commit_sha, v.document, v.loaded_at, COALESCE(max(a.activated_at), v.loaded_at)
		 FROM policy_versions v LEFT JOIN policy_activations a ON a.version_id = v.id
		 WHERE v.id = $1 GROUP BY v.id`, id))
}

func scanVersion(row *sql.Row) (Version, bool, error) {
	var v Version
	var body []byte
	err := row.Scan(&v.ID, &v.Commit, &body, &v.LoadedAt, &v.ActivatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Version{}, false, nil
	}
	if err != nil {
		return Version{}, false, err
	}
	if err := json.Unmarshal(body, &v.Tree); err != nil {
		return Version{}, false, fmt.Errorf("policy version %d: %w", v.ID, err)
	}
	return v, true, nil
}

// Costs is the ledger between two UTC days, both included.
type Costs struct {
	From  string     `json:"from"`
	To    string     `json:"to"`
	Days  []DayCost  `json:"days"`
	Tasks []TaskCost `json:"tasks"`
}

type DayCost struct {
	Day    string             `json:"day"`
	ByKind map[string]float64 `json:"by_kind"`
	Total  float64            `json:"total"`
}

type TaskCost struct {
	TaskID string     `json:"task_id"`
	EUR    float64    `json:"eur"`
	Lines  []CostLine `json:"lines"`
}

// CostLine is a task's spend on one ledger kind and ref: a model alias, a
// factoryd purpose and its alias (review/big), a tool, a
// resource.
type CostLine struct {
	Kind string  `json:"kind"`
	Ref  string  `json:"ref"`
	EUR  float64 `json:"eur"`
}

// DateLayout is the ledger's day format.
const DateLayout = "2006-01-02"

// Enforced is the spend the caps count at one moment: the ledger's spend
// of the UTC day and month and on the premium class in the month since
// their counts started, each with the outstanding holds that count
// against it, standing lines left out (holds.go's expressions, so these
// figures and the caps stop together).
type Enforced struct {
	Day, Month, Premium float64
	// DayAll, MonthAll and PremiumAll are the period's whole spend with
	// the holds, a reset or not.
	DayAll, MonthAll, PremiumAll float64
	// DayHit, MonthHit and PremiumHit say the cap is hit: the gateway
	// refused a call at it since its count started.
	DayHit, MonthHit, PremiumHit bool
	// DayReset, MonthReset and PremiumReset are the newest reset of the
	// current period, nil without one.
	DayReset, MonthReset, PremiumReset *CapReset
}

// CapReset is a human's reset of a cap's count at At: the cap's count
// restarts there, the policy's cap stays. Repository is the project's
// for CapProject, "" otherwise; BeforeEUR is the count the reset ended,
// holds included.
type CapReset struct {
	ID         int64
	Cap        string
	Repository string
	At         time.Time
	Login      string
	BeforeEUR  float64
}

// CapHit is whether a cap is hit: spend at or past it, or a refusal at
// it in its current period (Enforced's flags, the project's month spend).
func CapHit(spent, cap float64, refused bool) bool { return refused || cap > 0 && spent >= cap }

// refusedSince is whether the audit holds a refusal with decision since
// since, a timestamptz expression.
func refusedSince(decision, since string) string {
	return `EXISTS (SELECT 1 FROM audit WHERE decision = '` + decision + `' AND ts >= ` + since + `)`
}

// NewestResetSQL is cap's newest reset of repository, an SQL expression
// (an empty SQL string for the day's and the month's), in its UTC period
// of at, a timestamptz expression: id, at, login and before_eur for a
// LEFT JOIN LATERAL, no row without one.
func NewestResetSQL(cap, repository, at string) string {
	return `SELECT cr.id, cr.at, cr.login, cr.before_eur::float8 ` + capResetsSQL(cap, repository, at) + ` ORDER BY cr.at DESC, cr.id DESC LIMIT 1`
}

// LedgerEnforced reads the enforced spend of the UTC day and month of at.
func LedgerEnforced(ctx context.Context, db *sql.DB, at time.Time) (Enforced, error) {
	var e Enforced
	day, month, premium := CapReset{Cap: CapDay}, CapReset{Cap: CapMonth}, CapReset{Cap: CapPremium}
	err := db.QueryRowContext(ctx,
		`SELECT (`+daySpentSQL("$1::timestamptz")+` + `+heldSQL+`)::float8,
		        (`+MonthSpentSQL("$1::timestamptz")+` + `+heldSQL+`)::float8,
		        (`+PremiumMonthSpentSQL("$1::timestamptz")+` + `+premiumHeldSQL+`)::float8,
		        (`+ledgerSumSQL(dayRowsSQL("$1::timestamptz"))+` + `+heldSQL+`)::float8,
		        (`+MonthAllSQL("$1::timestamptz")+` + `+heldSQL+`)::float8,
		        (`+premiumMonthAllSQL("$1::timestamptz")+` + `+premiumHeldSQL+`)::float8,
		        `+refusedSince(RefusedDayCap, CapCountStartSQL(CapDay, "''", "$1::timestamptz"))+`,
		        `+refusedSince(RefusedMonthCap, CapCountStartSQL(CapMonth, "''", "$1::timestamptz"))+`,
		        `+refusedSince(RefusedPremiumCap, CapCountStartSQL(CapPremium, "''", "$1::timestamptz"))+`,
		        COALESCE(d.id, 0), COALESCE(d.at, 'epoch'), COALESCE(d.login, ''), COALESCE(d.before_eur, 0),
		        COALESCE(m.id, 0), COALESCE(m.at, 'epoch'), COALESCE(m.login, ''), COALESCE(m.before_eur, 0),
		        COALESCE(p.id, 0), COALESCE(p.at, 'epoch'), COALESCE(p.login, ''), COALESCE(p.before_eur, 0)
		   FROM (SELECT 1) one
		   LEFT JOIN LATERAL (`+NewestResetSQL(CapDay, "''", "$1::timestamptz")+`) d ON true
		   LEFT JOIN LATERAL (`+NewestResetSQL(CapMonth, "''", "$1::timestamptz")+`) m ON true
		   LEFT JOIN LATERAL (`+NewestResetSQL(CapPremium, "''", "$1::timestamptz")+`) p ON true`, // #nosec G202 -- every clause is the package's constant SQL; the time rides $1
		at).Scan(&e.Day, &e.Month, &e.Premium, &e.DayAll, &e.MonthAll, &e.PremiumAll, &e.DayHit, &e.MonthHit, &e.PremiumHit,
		&day.ID, &day.At, &day.Login, &day.BeforeEUR, &month.ID, &month.At, &month.Login, &month.BeforeEUR,
		&premium.ID, &premium.At, &premium.Login, &premium.BeforeEUR)
	if err != nil {
		return Enforced{}, err
	}
	if day.ID != 0 {
		e.DayReset = &day
	}
	if month.ID != 0 {
		e.MonthReset = &month
	}
	if premium.ID != 0 {
		e.PremiumReset = &premium
	}
	return e, nil
}

// StaleResetError refuses a reset pressed on a count that another reset
// has restarted since: Newest is the cap's newest reset in its period,
// which the press did not see.
type StaleResetError struct{ Newest CapReset }

func (e *StaleResetError) Error() string {
	return fmt.Sprintf("the %s cap's count was reset by %s at %s (reset %d) after the press saw it", e.Newest.Cap, e.Newest.Login, e.Newest.At.UTC().Format(time.RFC3339), e.Newest.ID)
}

// resetCounts are the counts a reset ends, by cap: SQL over the
// repository $2 and the clock $3.
var resetCounts = map[string]string{
	CapDay:     daySpentSQL("$3::timestamptz") + ` + ` + heldSQL,
	CapMonth:   MonthSpentSQL("$3::timestamptz") + ` + ` + heldSQL,
	CapProject: projectSpentSQL("$2", "$3::timestamptz") + ` + ` + projectHeldSQL("$2"),
	CapPremium: PremiumMonthSpentSQL("$3::timestamptz") + ` + ` + premiumHeldSQL,
	CapPool:    `COALESCE((SELECT sum((e.detail->>'amount_eur')::numeric) FROM events e WHERE ` + PoolCountedSQL("$2", "$3::timestamptz") + `), 0)`,
}

// resets refuses a cap no human resets, and a repository that does not
// fit the cap: a project's month cap and its pool reset with their
// repository, the others without one.
func resets(cap, repository string) error {
	if _, ok := resetCounts[cap]; !ok {
		return fmt.Errorf("cap %q: only the caps %s, %s, %s, %s and %s reset", cap, CapDay, CapMonth, CapProject, CapPremium, CapPool)
	}
	if capOfRepository(cap) != (repository != "") {
		return fmt.Errorf("cap %s of repository %q: the %s and %s caps reset with their repository, the %s, %s and %s caps without one", cap, repository, CapProject, CapPool, CapDay, CapMonth, CapPremium)
	}
	return nil
}

// ResetCap restarts cap's count for login at at, inside
// the cap's UTC period of at: the day's, the month's and the premium's
// with repository "", a project's month cap and its pool with its
// repository. The policy's cap stays. seen is
// the id of the newest reset of the cap in the period the press saw, 0
// for none: a newer one refuses the reset with *StaleResetError. Under
// LockHeadroom, no hold and no other reset lands between the count the
// reset ends and the reset.
func ResetCap(ctx context.Context, db *sql.DB, cap, repository, login string, seen int64, at time.Time) (CapReset, error) {
	if err := resets(cap, repository); err != nil {
		return CapReset{}, fmt.Errorf("reset: %w", err)
	}
	count := resetCounts[cap]
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return CapReset{}, err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after Commit; on an earlier error the tx is abandoned anyway
	if err := LockHeadroom(ctx, tx); err != nil {
		return CapReset{}, err
	}
	newest, err := NewestCapReset(ctx, tx, cap, repository, at)
	if err != nil {
		return CapReset{}, err
	}
	if newest != nil && newest.ID != seen {
		return CapReset{}, &StaleResetError{Newest: *newest}
	}
	r := CapReset{Cap: cap, Repository: repository, Login: login}
	// #nosec G202 -- count is resetCounts[cap], the package's own SQL
	if err := tx.QueryRowContext(ctx,
		`INSERT INTO cap_resets (cap, repository, at, login, before_eur) VALUES ($1, $2, $3, $4, `+count+`)
		 RETURNING id, at, before_eur::float8`, cap, repository, at, login).Scan(&r.ID, &r.At, &r.BeforeEUR); err != nil {
		return CapReset{}, err
	}
	if err := tx.Commit(); err != nil {
		return CapReset{}, err
	}
	return r, nil
}

// NewestCapReset is cap's newest reset of repository ("" for the day's,
// the month's and the premium's) in its UTC period of at
// (NewestResetSQL), nil without one.
func NewestCapReset(ctx context.Context, db rowQuerier, cap, repository string, at time.Time) (*CapReset, error) {
	if err := resets(cap, repository); err != nil {
		return nil, fmt.Errorf("newest reset: %w", err)
	}
	r := CapReset{Cap: cap, Repository: repository}
	err := db.QueryRowContext(ctx, NewestResetSQL(cap, "$1", "$2::timestamptz"), repository, at).Scan(&r.ID, &r.At, &r.Login, &r.BeforeEUR)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// CapResets are the resets with at in [from, to), newest first.
func CapResets(ctx context.Context, db *sql.DB, from, to time.Time) ([]CapReset, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT id, cap, repository, at, login, before_eur::float8 FROM cap_resets
		 WHERE at >= $1 AND at < $2 ORDER BY at DESC, id DESC`, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CapReset
	for rows.Next() {
		var r CapReset
		if err := rows.Scan(&r.ID, &r.Cap, &r.Repository, &r.At, &r.Login, &r.BeforeEUR); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func LedgerCosts(ctx context.Context, db *sql.DB, from, to time.Time) (Costs, error) {
	c := Costs{From: from.Format(DateLayout), To: to.Format(DateLayout), Days: []DayCost{}, Tasks: []TaskCost{}}
	rows, err := db.QueryContext(ctx,
		`SELECT to_char(day, 'YYYY-MM-DD'), kind, sum(eur)::float8 FROM ledger
		 WHERE day BETWEEN $1::date AND $2::date GROUP BY day, kind ORDER BY day, kind`, c.From, c.To)
	if err != nil {
		return Costs{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var day, kind string
		var eur float64
		if err := rows.Scan(&day, &kind, &eur); err != nil {
			return Costs{}, err
		}
		if n := len(c.Days); n == 0 || c.Days[n-1].Day != day {
			c.Days = append(c.Days, DayCost{Day: day, ByKind: map[string]float64{}})
		}
		d := &c.Days[len(c.Days)-1]
		d.ByKind[kind] = eur
		d.Total += eur
	}
	if err := rows.Err(); err != nil {
		return Costs{}, err
	}
	rows, err = db.QueryContext(ctx,
		`SELECT task_id, sum(eur)::float8 FROM ledger WHERE day BETWEEN $1::date AND $2::date
		 GROUP BY task_id ORDER BY 2 DESC, task_id`, c.From, c.To)
	if err != nil {
		return Costs{}, err
	}
	defer rows.Close()
	byTask := map[string]int{}
	for rows.Next() {
		var t TaskCost
		if err := rows.Scan(&t.TaskID, &t.EUR); err != nil {
			return Costs{}, err
		}
		byTask[t.TaskID] = len(c.Tasks)
		c.Tasks = append(c.Tasks, t)
	}
	if err := rows.Err(); err != nil {
		return Costs{}, err
	}
	rows, err = db.QueryContext(ctx,
		`SELECT task_id, kind, ref, sum(eur)::float8 FROM ledger WHERE day BETWEEN $1::date AND $2::date
		 GROUP BY task_id, kind, ref ORDER BY task_id, kind, ref`, c.From, c.To)
	if err != nil {
		return Costs{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var l CostLine
		if err := rows.Scan(&id, &l.Kind, &l.Ref, &l.EUR); err != nil {
			return Costs{}, err
		}
		if i, ok := byTask[id]; ok {
			c.Tasks[i].Lines = append(c.Tasks[i].Lines, l)
		}
	}
	return c, rows.Err()
}

// TaskLines are task taskID's spend by ledger kind and ref, ordered so.
func TaskLines(ctx context.Context, db *sql.DB, taskID string) ([]CostLine, error) {
	rows, err := db.QueryContext(ctx, `SELECT kind, ref, sum(eur)::float8 FROM ledger WHERE task_id = $1 GROUP BY kind, ref ORDER BY kind, ref`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CostLine
	for rows.Next() {
		var l CostLine
		if err := rows.Scan(&l.Kind, &l.Ref, &l.EUR); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// ModelCall is one model call's ledger row: its ref (the alias, or a
// factoryd purpose and its alias), when it was booked, its EUR and usage,
// and BookedOn, the task whose account a call made for the card was
// booked on, the project's chat task for a check-in ("" for the card's
// own).
type ModelCall struct {
	Ref      string
	At       time.Time
	EUR      float64
	BookedOn string
	Usage
}

// CallTotals is a task's audit call rows summed (roadmap 206): the tokens
// its calls reported — the stored fact — and, derived at read time, the
// modeled pay-as-you-go cost LiteLLM computed for them. Never money
// billed; never stored.
type CallTotals struct {
	Prompt, Cached, Output int
	ModeledEUR             float64
}

// ModelCalls are task taskID's model calls in the ledger, oldest first:
// its own, and those booked on another task's account for it (card).
func ModelCalls(ctx context.Context, db *sql.DB, taskID string) ([]ModelCall, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT ref, created_at, eur::float8, CASE WHEN task_id = $1 THEN '' ELSE task_id END, prompt_tokens, cached_tokens, output_tokens, body_bytes FROM ledger
		 WHERE (task_id = $1 OR card = $1) AND kind = 'model' ORDER BY id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var calls []ModelCall
	for rows.Next() {
		var c ModelCall
		if err := rows.Scan(&c.Ref, &c.At, &c.EUR, &c.BookedOn, &c.PromptTokens, &c.CachedTokens, &c.OutputTokens, &c.BodyBytes); err != nil {
			return nil, err
		}
		calls = append(calls, c)
	}
	return calls, rows.Err()
}
