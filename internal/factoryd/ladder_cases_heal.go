package factoryd

import (
	"context"
	"database/sql"
	"log"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
)

// CaseHealReport counts what ReconcileCases changed: Withdrawn the cases
// of ended cards, of replaced plan revisions and of merges the factory
// denied; Resolved the merge cases a decision ended; Moved the cases of
// cards that moved on with no answer; Opened the pending merge requests
// that had no case; Denied the pending merge requests of ended cards.
type CaseHealReport struct {
	Withdrawn, Resolved, Moved, Opened, Denied int
}

// openEach runs open on each of items, each in its own transaction as the
// events writer runs it inside its own, and counts the cases it opened.
func openEach[T any](ctx context.Context, db *sql.DB, items []T, open func(context.Context, *sql.Tx, T) (bool, error)) (int, error) {
	n := 0
	for _, item := range items {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return n, err
		}
		opened, err := open(ctx, tx, item)
		if err == nil {
			err = tx.Commit()
		}
		if err != nil {
			_ = tx.Rollback() // #nosec G104 -- the error that matters is err
			return n, err
		}
		if opened {
			n++
		}
	}
	return n, nil
}

// queryAll reads every row of query through scan, so its caller writes
// with the rows closed.
func queryAll[T any](ctx context.Context, db *sql.DB, query string, args []any, scan func(rowScanner) (T, error)) ([]T, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// CaseSignalTries is how many failed sends of one pending case signal end
// it, at a failure no retry cures: a frontend that is down or slow never
// ends a row. CaseSignalLogEvery is how many failed sends pass between one
// row's log lines, one an hour at the heal's minute. CaseSignalWait is how
// long a row waits for its own sender before the heal pass sends it, and
// caseSignalBatch how many one pass sends.
const (
	CaseSignalTries    = 60
	CaseSignalLogEvery = 60
	CaseSignalWait     = time.Minute
	caseSignalBatch    = 100
)

// resendCaseSignals sends each case signal still pending caseSignalWait
// after it was written again (a send that failed, or one factoryd's exit cut
// off), and ends it once a send delivers it, or its card's run is over, or a
// send no retry cures fails it once it failed caseSignalTries times. A run
// takes a second copy of either signal as a no-op.
func resendCaseSignals(ctx context.Context, store Store, wf Workflows, now time.Time) {
	rows, err := store.PendingCaseSignals(ctx, now.Add(-CaseSignalWait), caseSignalBatch)
	if err != nil {
		log.Printf("heal pass: pending case signals: %s", MaskedErr(err))
		return
	}
	scrub := redact.New()
	for _, p := range rows {
		done := kernel.Final(p.Status) || p.Kind == "human"
		if !done {
			err := wf.Signal(ctx, p.TaskID, p.Name, p.Signal)
			done = err == nil
			switch {
			case err == nil:
			case !retryableSignal(err) && p.Tries+1 >= CaseSignalTries:
				log.Printf("heal pass: case %d's %s to task %s: no send delivered it in %d tries, it ends: %s", p.CaseID, p.Name, p.TaskID, p.Tries+1,
					scrub.String(err.Error()))
				done = true
			case p.Tries%CaseSignalLogEvery == 0:
				log.Printf("heal pass: case %d's %s to task %s failed %d times, now: %s", p.CaseID, p.Name, p.TaskID, p.Tries+1, scrub.String(err.Error()))
			}
		}
		if err := store.SettleCaseSignal(ctx, p.CaseID, p.Name, done); err != nil {
			log.Printf("heal pass: case %d's %s: %s", p.CaseID, p.Name, MaskedErr(err))
		}
	}
}

// reconcileCases runs ReconcileCases on every project's repository and
// logs what it changed.
func reconcileCases(ctx context.Context, store Store, projects interface {
	Projects(ctx context.Context) ([]kernel.Project, error)
}) {
	if projects == nil {
		return
	}
	ps, err := projects.Projects(ctx)
	if err != nil {
		log.Printf("heal pass: cases: projects: %s", MaskedErr(err))
		return
	}
	for _, p := range ps {
		if p.Repository == "" {
			continue
		}
		r, err := store.ReconcileCases(ctx, p.Repository)
		if err != nil {
			log.Printf("heal pass: cases of %s: %s", p.Repository, MaskedErr(err))
			continue
		}
		if r != (CaseHealReport{}) {
			log.Printf("heal pass: cases of %s: %d withdrawn, %d resolved, %d moved on, %d opened, %d merge requests of ended cards denied",
				p.Repository, r.Withdrawn, r.Resolved, r.Moved, r.Opened, r.Denied)
		}
	}
}
