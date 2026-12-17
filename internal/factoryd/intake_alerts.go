package factoryd

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Alert kinds: an activity past its policy bound, a session
// supervisor trip, an agent asking the issue author.
const (
	AlertGateBound      = "gate_bound"
	AlertSupervisorTrip = "supervisor_trip"
	AlertInfoRequest    = "info_request"
	// AlertSigNoz is a SigNoz alert in a project's namespace, filed as a
	// bug issue (Task 70).
	AlertSigNoz = "alert"
	// AlertConfigRejected is a commit of the configuration tree factoryd
	// refused, filed as a human-lane issue on the tree's repository.
	AlertConfigRejected = "config_rejected"
	// AlertScreening is the screening stage's suspect verdict:
	// real when a human closes the issue, noise when one lets it run.
	AlertScreening = "screening"
	// AlertMonthCap is the month's variable spend at 50, 80 and 100 percent
	// of budget.month_eur, one row each per UTC month (fingerprint
	// month/percent); the cap's also files a human-lane issue.
	AlertMonthCap = "month_cap"
	// AlertChainRed and AlertChainStalled are the chain poller's rules:
	// a repository's head run concluded red, or its chain sat past the
	// stall bound — one open row per project (fingerprint the
	// repository), resolved when a green head concludes.
	AlertChainRed     = "chain_red"
	AlertChainStalled = "chain_stalled"
	// AlertChainUncarried is a merged card the chain never carried past the
	// project's stall bound, one open row per card (fingerprint repository
	// and id), resolved when the card gains a carry row or leaves merged.
	AlertChainUncarried = "chain_uncarried"
	// AlertImage is the imager's: an invalid factory/images.yaml (source
	// file), an image above policy.MaxImageBytes (size), a pin pull request
	// it will not or cannot merge (pin), a pinned digest the images key did
	// not sign (unsigned); one row per fingerprint, ever.
	AlertImage = "image"
)

// An alert's verdict: it pointed at a real problem, or it was noise.
const (
	VerdictReal  = "real"
	VerdictNoise = "noise"
	// VerdictUnjudged closes an info_request alert whose task ended before
	// an approver judged it.
	VerdictUnjudged = "unjudged"
	// VerdictSameCause is how the escalation alerts before the case judged a
	// second escalation of one fault: its detail's same_as names the first
	// card's task. Nothing judges one now; the rows stay readable.
	VerdictSameCause = "same_cause"
)

// Alert is an alerts row. A machine that decides at once (the supervisor)
// writes the verdict with the row; an info request's verdict is a human's.
type Alert struct {
	ID   int64
	Kind string
	// Source is gate_bound's activity, supervisor_trip's detector,
	// month_cap's percent, and the asker of the escalation alerts before
	// the case (escalationSource), which stay readable.
	Source     string
	TaskID     string
	RaisedAt   time.Time
	BoundS     int // gate_bound only
	ResolvedAt *time.Time
	Verdict    string // "" while open
	ResolvedBy string
	// Fingerprint is the SigNoz alert's (kind alert), the refused commit
	// (kind config_rejected).
	Fingerprint string
	Detail      map[string]any
}

// tripVerdict is a supervisor decision as an alert verdict: a continue or
// a gate's wait found the trip was noise, every other action acted on a
// real problem.
func tripVerdict(a sessionfacts.SupervisorAction) string {
	if a == sessionfacts.ActionContinue || a == sessionfacts.ActionWait {
		return VerdictNoise
	}
	return VerdictReal
}

// intakeStore is the intake part's store: its SQL on the base's pool.
type intakeStore struct{ *storeBase }

func (s *intakeStore) InsertAlert(ctx context.Context, a Alert) (int64, error) {
	if a.Detail == nil {
		a.Detail = map[string]any{}
	}
	detail, err := json.Marshal(a.Detail)
	if err != nil {
		return 0, err
	}
	var id int64
	err = s.db.QueryRowContext(ctx,
		`INSERT INTO alerts (kind, source, task_id, bound_s, verdict, resolved_by, resolved_at, detail, fingerprint)
		 VALUES ($1, $2, NULLIF($3, ''), NULLIF($4, 0), NULLIF($5, ''), NULLIF($6, ''), CASE WHEN $5 <> '' THEN now() END, $7::jsonb, NULLIF($8, ''))
		 ON CONFLICT DO NOTHING RETURNING id`, a.Kind, a.Source, a.TaskID, a.BoundS, a.Verdict, a.ResolvedBy, detail, a.Fingerprint).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil // the task's open screening alert, or the month's month_cap alert at the percent, exists
	}
	return id, err
}

const alertColumns = `id, kind, source, COALESCE(task_id, ''), raised_at, COALESCE(bound_s, 0), resolved_at,
	COALESCE(verdict, ''), COALESCE(resolved_by, ''), COALESCE(fingerprint, ''), detail`

func scanAlert(row interface{ Scan(...any) error }) (Alert, error) {
	var a Alert
	var detail []byte
	if err := row.Scan(&a.ID, &a.Kind, &a.Source, &a.TaskID, &a.RaisedAt, &a.BoundS, &a.ResolvedAt,
		&a.Verdict, &a.ResolvedBy, &a.Fingerprint, &detail); err != nil {
		return Alert{}, err
	}
	return a, json.Unmarshal(detail, &a.Detail)
}

// Alerts lists the newest limit alerts, newest first.
func (s *intakeStore) Alerts(ctx context.Context, limit int) ([]Alert, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+alertColumns+` FROM alerts ORDER BY id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Alert
	for rows.Next() {
		a, err := scanAlert(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// NewestAlertRows is the newest alerts row of kind of each fingerprint
// whose detail names namespace, every namespace for "", oldest first.
func (s *intakeStore) NewestAlertRows(ctx context.Context, kind, namespace string) ([]Alert, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+alertColumns+` FROM (
		SELECT DISTINCT ON (fingerprint) * FROM alerts WHERE kind = $1 AND fingerprint IS NOT NULL ORDER BY fingerprint, id DESC) newest
		WHERE $2 = '' OR detail->>'namespace' = $2 ORDER BY id`, kind, namespace)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Alert
	for rows.Next() {
		a, err := scanAlert(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// AlertByFingerprint is the newest SigNoz alert row of fingerprint.
func (s *intakeStore) AlertByFingerprint(ctx context.Context, kind, fingerprint string) (Alert, bool, error) {
	a, err := scanAlert(s.db.QueryRowContext(ctx,
		`SELECT `+alertColumns+` FROM alerts WHERE fingerprint = $1 AND kind = $2 ORDER BY id DESC LIMIT 1`, fingerprint, kind))
	if errors.Is(err, sql.ErrNoRows) {
		return Alert{}, false, nil
	}
	return a, err == nil, err
}

// AlertByTask is the newest alert of kind linked to task taskID.
func (s *intakeStore) AlertByTask(ctx context.Context, kind, taskID string) (Alert, bool, error) {
	a, err := scanAlert(s.db.QueryRowContext(ctx,
		`SELECT `+alertColumns+` FROM alerts WHERE task_id = $1 AND kind = $2 ORDER BY id DESC LIMIT 1`, taskID, kind))
	if errors.Is(err, sql.ErrNoRows) {
		return Alert{}, false, nil
	}
	return a, err == nil, err
}

// MergeAlertDetail merges detail into alert id's.
func (s *intakeStore) MergeAlertDetail(ctx context.Context, id int64, detail map[string]any) error {
	b, err := detailJSON(detail)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE alerts SET detail = detail || $2::jsonb WHERE id = $1`, id, b)
	return OneRow(res, err, "alert")
}

// detailJSON is detail as the JSON object a write merges into a row's
// detail: no detail merges as {}, where JSON null would turn the row's
// object into an array.
func detailJSON(detail map[string]any) ([]byte, error) {
	if detail == nil {
		return []byte("{}"), nil
	}
	return json.Marshal(detail)
}

// JudgeTaskAlerts sets verdict on task's alert rows of kind that have none.
func (s *intakeStore) JudgeTaskAlerts(ctx context.Context, taskID, kind, verdict, by string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE alerts SET verdict = $2, resolved_by = $3, resolved_at = now()
		 WHERE task_id = $1 AND kind = $4 AND verdict IS NULL`, taskID, verdict, by, kind)
	return err
}

// JudgeOpenTaskAlerts closes every open alert of the task, of any kind.
func (s *intakeStore) JudgeOpenTaskAlerts(ctx context.Context, taskID, verdict, by string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE alerts SET verdict = $2, resolved_by = $3, resolved_at = now()
		 WHERE task_id = $1 AND verdict IS NULL`, taskID, verdict, by)
	return err
}

func (s *intakeStore) ScreeningLetRun(ctx context.Context, taskID string) (bool, error) {
	var let bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM alerts WHERE task_id = $1 AND kind = $2 AND verdict = $3)`,
		taskID, AlertScreening, VerdictNoise).Scan(&let)
	return let, err
}

// ResolveAlert is a machine's verdict on an open alert of kind (the gate
// supervisor's on a gate_bound, a loaded commit's on a config_rejected),
// detail merged in; ErrNotFound when there is none.
func (s *intakeStore) ResolveAlert(ctx context.Context, id int64, kind, verdict, by string, detail map[string]any) error {
	b, err := detailJSON(detail)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, resolveAlertSQL, id, verdict, by, b, kind)
	return OneRow(res, err, "open "+kind+" alert")
}

const resolveAlertSQL = `UPDATE alerts SET verdict = $2, resolved_by = $3, resolved_at = now(), detail = detail || $4::jsonb
	WHERE id = $1 AND kind = $5 AND verdict IS NULL`

// CloseClearedCard judges alert alertID unjudged by factoryd, closed as
// cleared, and moves human card taskID from its wait to closed for reason,
// as EndClosed does, both or neither: a row either update misses rolls
// both back with ErrNotFound.
// The task's status event is recorded after the commit, as changeStatus
// does, so a failed record never undoes the close.
func (s *intakeStore) CloseClearedCard(ctx context.Context, alertID int64, taskID, reason string) error {
	b, err := json.Marshal(map[string]any{"closed": "cleared"})
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	res, err := tx.ExecContext(ctx, resolveAlertSQL, alertID, VerdictUnjudged, kernel.FactoryDecider, b, AlertSigNoz)
	if err := OneRow(res, err, "open "+AlertSigNoz+" alert"); err != nil {
		return err
	}
	events, changed, err := ChangeStatusOn(ctx, tx, TransitionSet+`, closing_reason = $4`, TransitionWhere, taskID, "closed", HumanCardWaits, reason)
	if err == nil && !changed {
		err = fmt.Errorf("task %s: %w (not waiting, cannot move to closed)", taskID, kernel.ErrNotFound)
	}
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.RecordStatus(ctx, events)
	return nil
}

// SetAskFace writes card t's objective and why line, merges facts into
// its live case caseID and stores face on the case's ask row, in one
// transaction; OneRow answers ErrNotFound for an unknown card or a case
// that ended.
func (s *intakeStore) SetAskFace(ctx context.Context, t kernel.Task, caseID int64, facts, face map[string]any) error {
	b, err := json.Marshal(facts)
	if err != nil {
		return err
	}
	k, err := json.Marshal(face)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	res, err := tx.ExecContext(ctx, `UPDATE tasks SET objective = $2, why = $3 WHERE id = $1`, t.ID, t.Objective, t.Why)
	if err := OneRow(res, err, "task "+t.ID); err != nil {
		return err
	}
	res, err = tx.ExecContext(ctx, `UPDATE cases SET facts = facts || $3::jsonb WHERE id = $1 AND task_id = $2 AND `+caseLive, caseID, t.ID, string(b))
	if err := OneRow(res, err, fmt.Sprintf("live case %d of task %s", caseID, t.ID)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, caseFaceSQL, caseID, k, kernel.EventQuestionAsked); err != nil {
		return err
	}
	return tx.Commit()
}

// SetAlertTask links alert id to the task filed for it, detail merged in.
func (s *intakeStore) SetAlertTask(ctx context.Context, id int64, taskID string, detail map[string]any) error {
	b, err := detailJSON(detail)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE alerts SET task_id = $2, detail = detail || $3::jsonb WHERE id = $1`, id, taskID, b)
	return OneRow(res, err, "alert")
}

// ResolveChainAlerts resolves a repository's open chain alerts: its head
// concluded green, the red or stall it raised was real and is mended.
func (s *intakeStore) ResolveChainAlerts(ctx context.Context, repository string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE alerts SET verdict = $2, resolved_by = $3, resolved_at = now()
		WHERE kind = ANY($4) AND fingerprint = $1 AND verdict IS NULL`,
		repository, VerdictReal, "factoryd", []string{AlertChainRed, AlertChainStalled})
	return err
}

// ResolveChainUncarried resolves repository's open chain_uncarried alerts
// whose fingerprint standing does not name: their cards are carried, or
// no longer merged.
func (s *intakeStore) ResolveChainUncarried(ctx context.Context, repository string, standing []string) error {
	if standing == nil {
		standing = []string{} // a nil array is NULL, and <> ALL(NULL) matches nothing
	}
	_, err := s.db.ExecContext(ctx, `UPDATE alerts SET verdict = $2, resolved_by = $3, resolved_at = now()
		WHERE kind = $4 AND source = $1 AND verdict IS NULL AND fingerprint <> ALL($5)`,
		repository, VerdictReal, "factoryd", AlertChainUncarried, standing)
	return err
}

// AlertCount is the number of alerts of one kind and verdict ("open" for
// none yet).
type AlertCount struct {
	Kind, Verdict string
	N             int64
}

func (s *intakeStore) AlertCounts(ctx context.Context) ([]AlertCount, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT kind, coalesce(verdict, 'open'), count(*) FROM alerts GROUP BY 1, 2`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AlertCount
	for rows.Next() {
		var c AlertCount
		if err := rows.Scan(&c.Kind, &c.Verdict, &c.N); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// alertKinds are the alerts table's kinds, reported by
// factory.alert.count with every verdict.
var alertKinds = []string{AlertGateBound, AlertSupervisorTrip, AlertInfoRequest, AlertSigNoz, AlertScreening, AlertMonthCap, AlertChainRed, AlertChainStalled, AlertChainUncarried, AlertImage}

// RegisterAlertCount exports factory.alert.count{kind,verdict}, read from
// the alerts table at each export: every kind and verdict, 0 when the table
// has none, so a count whose rows moved on (open to real) drops to 0
// rather than standing at its last value.
func RegisterAlertCount(meter metric.Meter, counts func(context.Context) ([]AlertCount, error)) error {
	_, err := meter.Int64ObservableUpDownCounter("factory.alert.count",
		metric.WithDescription("alerts per kind and verdict (open until one is set)"),
		metric.WithInt64Callback(func(ctx context.Context, obs metric.Int64Observer) error {
			rows, err := counts(ctx)
			if err != nil {
				return err
			}
			n := map[[2]string]int64{}
			for _, k := range alertKinds {
				for _, v := range []string{VerdictReal, VerdictNoise, VerdictUnjudged, VerdictSameCause, "open"} {
					n[[2]string{k, v}] = 0
				}
			}
			for _, r := range rows {
				n[[2]string{r.Kind, r.Verdict}] = r.N
			}
			for kv, c := range n {
				obs.Observe(c, metric.WithAttributes(attribute.String("kind", kv[0]), attribute.String("verdict", kv[1])))
			}
			return nil
		}))
	return err
}
