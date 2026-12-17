package factoryd

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
)

// chainStore is the chain part's store: its SQL on the base's pool.
type chainStore struct{ *storeBase }

// ChainHead is the newest main run whose pull requests chain_runs records.
func (s *chainStore) ChainHead(ctx context.Context, repository string) (int64, error) {
	var head int64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(max(run_id), 0) FROM chain_runs WHERE repository = $1`, repository).Scan(&head)
	return head, err
}

// ChainCovered lists repository's merged cards a green chain covers, each
// with the newest green run that covers it: a card whose carry row is
// recorded and that the newest green run on main sits at or after — so a
// green run later than the card's own red carry deploys it (the deployed
// digest holds the change), and a card nothing recorded yet does not
// cover. The map is the reconciler's list and the merged inform's
// covered fact.
func (s *chainStore) ChainCovered(ctx context.Context, repository string) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, `+chainGreen+` FROM tasks
		WHERE repository = $1 AND status = 'merged' AND pr_number > 0 AND `+chainCovers, repository)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	covered := map[string]int64{}
	for rows.Next() {
		var id string
		var run int64
		if err := rows.Scan(&id, &run); err != nil {
			return nil, err
		}
		covered[id] = run
	}
	return covered, rows.Err()
}

// MergedCardCommits maps those of shas that are the merge commit of a
// card of repository to that card's pull request, whatever the card's
// status: the queue records the commit at the merge, before Finish moves
// the card to merged.
func (s *chainStore) MergedCardCommits(ctx context.Context, repository string, shas []string) (map[string]int64, error) {
	return s.commitCards(ctx, `SELECT merge_commit, pr_number FROM tasks
		WHERE repository = $1 AND pr_number > 0 AND merge_commit = ANY($2)`, repository, shas)
}

// UncarriedMerged lists the merged cards of repository with a pull
// request and no carry row, the merge commit recorded or not: the cards
// the late mapping gives a row, and those a silent chain alerts for.
func (s *chainStore) UncarriedMerged(ctx context.Context, repository string) ([]kernel.Task, error) {
	return s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks
		WHERE repository = $1 AND status = 'merged' AND pr_number > 0
		AND NOT EXISTS (SELECT 1 FROM chain_runs c WHERE c.repository = tasks.repository AND c.pr_number = tasks.pr_number)
		ORDER BY id`, repository)
}

func (s *chainStore) commitCards(ctx context.Context, query string, args ...any) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	commits := map[string]int64{}
	for rows.Next() {
		var sha string
		var pr int64
		if err := rows.Scan(&sha, &pr); err != nil {
			return nil, err
		}
		commits[sha] = pr
	}
	return commits, rows.Err()
}

// ChainCard is repository's newest card of source, a repair or a stall
// card: a new one is filed only once the newest no longer holds the
// repository, so the newest is the one that acts.
func (s *chainStore) ChainCard(ctx context.Context, repository, source string) (kernel.Task, bool, error) {
	return s.oneTask(ctx, `repository = $1 AND source = $2 ORDER BY created_at DESC, id DESC LIMIT 1`, repository, source)
}

// ChainCarriedIssues are the issue numbers of the cards whose change
// repository's head at sha carried, ascending: what a repair card
// repairs for.
func (s *chainStore) ChainCarriedIssues(ctx context.Context, repository, sha string) ([]int64, error) {
	return s.issueNumbers(ctx, `SELECT t.issue_number FROM tasks t
		JOIN chain_runs c ON c.repository = t.repository AND c.pr_number = t.pr_number
		WHERE t.repository = $1 AND c.sha = $2 AND c.pr_number > 0 AND t.issue_number > 0
		ORDER BY t.issue_number`, repository, sha)
}

// ChainHeldIssues are the issue numbers of repository's merged cards no
// green chain covers yet, ascending: every card a stalled head holds,
// whichever commit carried it.
func (s *chainStore) ChainHeldIssues(ctx context.Context, repository string) ([]int64, error) {
	return s.issueNumbers(ctx, `SELECT issue_number FROM tasks
		WHERE repository = $1 AND status = 'merged' AND pr_number > 0 AND issue_number > 0 AND NOT `+chainCovers+`
		ORDER BY issue_number`, repository)
}

// issueNumbers reads query's ascending issue numbers, each once.
func (s *chainStore) issueNumbers(ctx context.Context, query string, args ...any) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var n int64
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1] != n {
			out = append(out, n)
		}
	}
	return out, rows.Err()
}

// RecordChainRun upserts one pull request's row to the run that carries
// it; a newer run wins, a fold's carry moving the change to the fold.
// run is the id the API speaks, index the run's number on the forge, 0
// when it reports none — and never erases a number the row already has.
func (s *chainStore) RecordChainRun(ctx context.Context, repository string, pr int64, sha string, run, index int64, status string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO chain_runs (repository, pr_number, sha, run_id, run_index, status, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, now())
		ON CONFLICT (repository, pr_number) DO UPDATE SET sha = $3, run_id = $4,
			run_index = CASE WHEN $5 > 0 THEN $5 ELSE chain_runs.run_index END,
			status = $6, updated_at = now()
		WHERE chain_runs.run_id < $4`, repository, pr, sha, run, index, status)
	return err
}

// RecordChainHead upserts the head row (pr 0) to sha's chain verdict —
// the AND of every run on the commit and every required context — at
// run, the newest: an older run never unseats it, and a verdict the row
// already carries leaves it untouched. A pending never unseats a stall
// the row records; a newer run or a real verdict still rewrites. The
// stall ladder stays with its commit: a new commit clears it.
func (s *chainStore) RecordChainHead(ctx context.Context, repository, sha string, run, index int64, status string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO chain_runs (repository, pr_number, sha, run_id, run_index, status, updated_at)
		VALUES ($1, 0, $2, $3, $4, $5, now())
		ON CONFLICT (repository, pr_number) DO UPDATE SET sha = $2, run_id = $3,
			run_index = CASE WHEN $4 > 0 THEN $4 ELSE chain_runs.run_index END,
			status = $5, updated_at = now(),
			rerun_at = CASE WHEN chain_runs.sha = $2 THEN chain_runs.rerun_at END,
			dismissed_at = CASE WHEN chain_runs.sha = $2 THEN chain_runs.dismissed_at END
		WHERE chain_runs.run_id <= $3 AND (chain_runs.sha <> $2 OR chain_runs.run_id <> $3 OR chain_runs.status <> $5)
		AND NOT (chain_runs.status = 'stalled' AND $5 = 'pending' AND chain_runs.run_id = $3 AND chain_runs.sha = $2)`,
		repository, sha, run, index, status)
	return err
}

// ChainGreen is the newest green run any of repository's rows records, 0
// for none: the run the coverage read compares against.
func (s *chainStore) ChainGreen(ctx context.Context, repository string) (int64, error) {
	var green int64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(max(run_id), 0) FROM chain_runs
		WHERE repository = $1 AND status = 'success'`, repository).Scan(&green)
	return green, err
}

// RecordChainGreen upserts the green row (pr -1) to run, a run whose
// commit's verdict is green: a run no pull request rides that went green
// while a newer run waited is in no other row, and its green still covers
// every card carried before it. An older run never unseats it.
func (s *chainStore) RecordChainGreen(ctx context.Context, repository, sha string, run, index int64) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO chain_runs (repository, pr_number, sha, run_id, run_index, status, updated_at)
		VALUES ($1, -1, $2, $3, $4, 'success', now())
		ON CONFLICT (repository, pr_number) DO UPDATE SET sha = $2, run_id = $3, run_index = $4, updated_at = now()
		WHERE chain_runs.run_id < $3`, repository, sha, run, index)
	return err
}

// RecordChainStall marks repository's head row of sha stalled: pending
// past the project's stall bound. It moves no updated_at — the row keeps
// the time its pending was first recorded, the durable stall clock a
// restarted factoryd reads.
func (s *chainStore) RecordChainStall(ctx context.Context, repository, sha string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE chain_runs SET status = 'stalled'
		WHERE repository = $1 AND sha = $2 AND pr_number = 0 AND status = 'pending'`, repository, sha)
	return err
}

// UnmappedChainRuns lists the chain rows whose forge number is still
// unset, by repository: the ids the one-time backfill walks the runs API
// for.
func (s *chainStore) UnmappedChainRuns(ctx context.Context) (map[string][]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT repository, run_id FROM chain_runs
		WHERE run_index = 0 AND run_id > 0 ORDER BY repository, run_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]int64{}
	for rows.Next() {
		var repository string
		var id int64
		if err := rows.Scan(&repository, &id); err != nil {
			return nil, err
		}
		out[repository] = append(out[repository], id)
	}
	return out, rows.Err()
}

// SetChainRunIndex sets one chain row's forge number by its API id.
func (s *chainStore) SetChainRunIndex(ctx context.Context, repository string, runID, index int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE chain_runs SET run_index = $3
		WHERE repository = $1 AND run_id = $2`, repository, runID, index)
	return err
}

// ChainHeadSince is the head row of sha's last change: with a pending
// verdict standing still it is the time the pending was first recorded.
func (s *chainStore) ChainHeadSince(ctx context.Context, repository, sha string) (time.Time, bool, error) {
	var since time.Time
	err := s.db.QueryRowContext(ctx, `SELECT updated_at FROM chain_runs
		WHERE repository = $1 AND sha = $2 AND pr_number = 0`, repository, sha).Scan(&since)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	return since, err == nil, err
}

// ChainLadder reads the stall ladder of repository's head row of sha;
// none without the row.
func (s *chainStore) ChainLadder(ctx context.Context, repository, sha string) (ChainLadder, error) {
	var rerun sql.NullTime
	var l ChainLadder
	err := s.db.QueryRowContext(ctx, `SELECT rerun_at, dismissed_at IS NOT NULL FROM chain_runs
		WHERE repository = $1 AND sha = $2 AND pr_number = 0`, repository, sha).Scan(&rerun, &l.Dismissed)
	if errors.Is(err, sql.ErrNoRows) {
		return ChainLadder{}, nil
	}
	l.RerunAt = rerun.Time
	return l, err
}

// ChainHeadRow is repository's head row: the commit the chain is at and
// its status; false with none.
func (s *chainStore) ChainHeadRow(ctx context.Context, repository string) (sha, status string, ok bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT sha, status FROM chain_runs WHERE repository = $1 AND pr_number = 0`, repository).Scan(&sha, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	return sha, status, err == nil, err
}

// MarkChainRerun stamps repository's head row of sha re-run now.
func (s *chainStore) MarkChainRerun(ctx context.Context, repository, sha string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE chain_runs SET rerun_at = now()
		WHERE repository = $1 AND sha = $2 AND pr_number = 0`, repository, sha)
	return err
}

// DismissChainStall is a member's dismissal of the stall of repository's
// head at sha: the head row dismissed until a new commit takes it, and
// the open chain_stalled alert resolved noise by by. A head that moved on
// from sha, or concluded, refuses with ErrStallGone and changes nothing.
func (s *chainStore) DismissChainStall(ctx context.Context, repository, sha, by string) error {
	var head, status string
	// the final read sees the row as the statement began: the updates
	// change neither its commit nor its status
	err := s.db.QueryRowContext(ctx, `WITH head AS (UPDATE chain_runs SET dismissed_at = now()
			WHERE repository = $1 AND pr_number = 0 AND sha = $2 AND status IN ('pending', 'stalled') RETURNING 1),
		resolved AS (UPDATE alerts SET verdict = $3, resolved_by = $4, resolved_at = now()
			WHERE kind = $5 AND fingerprint = $1 AND verdict IS NULL AND EXISTS (SELECT 1 FROM head))
		SELECT sha, status FROM chain_runs WHERE repository = $1 AND pr_number = 0`,
		repository, sha, alerts.VerdictNoise, by, alerts.AlertChainStalled).Scan(&head, &status)
	switch {
	case err != nil:
		return err
	case head != sha:
		return ErrStallGone{Head: head}
	case status != "pending" && status != "stalled":
		return ErrStallGone{Head: head, Verdict: verdictWord(status)}
	}
	return nil
}

// UnsettledChainCommits lists the commits of shas with a carry row in
// repository not yet success: the runs the refresh reads again. A green
// row is final; a red one can still turn green by a manual re-run.
func (s *chainStore) UnsettledChainCommits(ctx context.Context, repository string, shas []string) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT sha FROM chain_runs
		WHERE repository = $1 AND pr_number > 0 AND status <> 'success' AND sha = ANY($2)`, repository, shas)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var sha string
		if err := rows.Scan(&sha); err != nil {
			return nil, err
		}
		out[sha] = true
	}
	return out, rows.Err()
}

// RefreshChainStatus moves the rows of sha's pull requests to a status
// the run reached — or to the stall their head records, so a merged
// card the chain holds reads it. The head row is never a run's to move:
// only its own verdict (RecordChainHead) or its stall (RecordChainStall)
// writes it.
func (s *chainStore) RefreshChainStatus(ctx context.Context, repository, sha, status string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE chain_runs SET status = $3, updated_at = now()
		WHERE repository = $1 AND sha = $2 AND pr_number > 0 AND status <> $3`, repository, sha, status)
	return err
}

// RecordCIRun appends a finished run to ci_runs: the first run of a
// (repository, commit) stands, a re-run writes nothing.
func (s *chainStore) RecordCIRun(ctx context.Context, repository, commit string, pushedAt time.Time, durationMS int64) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO ci_runs (repository, commit, pushed_at, duration_ms) VALUES ($1, $2, $3, $4)
		 ON CONFLICT (repository, commit) DO NOTHING`,
		repository, commit, pushedAt, durationMS)
	return err
}

// ChainLadder is the stall ladder on a head row: when its commit's one
// re-run was made, zero before it, and whether a member dismissed the
// stall.
type ChainLadder struct {
	RerunAt   time.Time
	Dismissed bool
}

// ErrStallGone refuses a stall card's answer once the stall it asks about
// stands no more: the repository's head moved on to Head, or the card's
// own commit concluded Verdict, green or red.
type ErrStallGone struct{ Head, Verdict string }

func (e ErrStallGone) Error() string {
	if e.Verdict != "" {
		return "the head concluded " + e.Verdict + "; this stall no longer stands"
	}
	return "the head moved on to " + textutil.ShortSHA(e.Head) + "; this stall no longer stands"
}

// verdictWord is a concluded head verdict as a person reads it.
func verdictWord(verdict string) string {
	if verdict == "success" {
		return "green"
	}
	return "red"
}
