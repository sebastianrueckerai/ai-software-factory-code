package codehealth

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// Every query reads one repository over [from, to): from inclusive, to
// exclusive, the bounds the metrics page's window uses.

// Entry is one row of a top list: a file or a directory ("" is the
// repository's root) and its value. Cards is the cards behind a median.
type Entry struct {
	Name  string  `json:"name"`
	Value float64 `json:"value"`
	Cards int     `json:"cards,omitempty"`
}

// Pair is two files that change together: the commits they share and the
// share of the less-changed file's commits.
type Pair struct {
	A      string  `json:"a"`
	B      string  `json:"b"`
	Shared int     `json:"shared"`
	Share  float64 `json:"share"`
}

// Totals are the project values of a span over its merged cards.
type Totals struct {
	Cards      int
	Defects    int
	Failed     int
	MedianCost float64
	HasCost    bool
}

const (
	topN = 10
	// every row, for a rank among all
	allRows = math.MaxInt32
	// a commit that changes more files than this is a bulk change, not a
	// signal of coupling
	bulkFiles    = 50
	togetherMin  = 5
	costMinCards = 3

	dirOf = `COALESCE(substring(%s from '^(.*)/'), '')`

	// the project's cards that have a merge commit: the card a commit
	// belongs to is the task whose merge_commit is that commit
	cardsOf = `t.repository = $1 AND t.kind <> 'chat' AND t.source <> '` + kernel.SourceRoll + `' AND t.merge_commit <> ''`
	merged  = `t.status = 'done' AND t.finished_at >= $2 AND t.finished_at < $3`
	cost    = `(SELECT COALESCE(sum(l.eur), 0) FROM ledger l WHERE l.task_id = %s)::float8`

	// alertFixes are the cards that fixed an alert, with the time each
	// finished: the first done card of the alert's fingerprint after it
	alertFixes = `SELECT f.id, f.finished_at AS at FROM alerts a JOIN tasks ot ON ot.id = a.task_id
		CROSS JOIN LATERAL (SELECT t.id, t.finished_at FROM tasks t WHERE t.alert_fingerprint = a.fingerprint AND t.alert_fingerprint <> '' AND t.status = 'done' AND t.finished_at > a.raised_at ORDER BY t.finished_at, t.id LIMIT 1) f
		WHERE a.kind = 'alert' AND ot.repository = $1`
)

// cardDirs is each card's directory, the one its commit changed the most
// lines in (ties: the alphabetically first), for the cards where selects.
func cardDirs(where string) string {
	return fmt.Sprintf(`SELECT DISTINCT ON (id) id, dir FROM (
		SELECT t.id, `+dirOf+` AS dir, sum(cc.added + cc.deleted) AS n
		FROM tasks t JOIN code_changes cc ON cc.repository = t.repository AND cc.commit = t.merge_commit
		WHERE `+cardsOf+` AND (%s) GROUP BY 1, 2) x ORDER BY id, n DESC, dir`, "cc.path", where)
}

func (s *Store) entries(ctx context.Context, query string, args ...any) ([]Entry, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Entry
	for rows.Next() {
		var e Entry
		if err := rows.Scan(&e.Name, &e.Value, &e.Cards); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// HasChanges reports whether any change of the repository is stored.
func (s *Store) HasChanges(ctx context.Context, repository string) (bool, error) {
	var has bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM code_changes WHERE repository = $1)`, repository).Scan(&has)
	return has, err
}

// named is the CTE named(commit, committed_at, path, added, deleted): each
// change of the repository under the name its file holds last. A rename
// carries to the new name the rows of the old name that are older than the
// rename, so a name given away and used again is a new file from its newest
// creation. Every query of files reads it.
const named = `ren AS (
			SELECT commit, path, previous_path AS prev, committed_at AS at FROM code_changes WHERE repository = $1 AND previous_path IS NOT NULL),
		nx AS (
			SELECT DISTINCT ON (cc.commit, cc.path) cc.commit, cc.committed_at, cc.path, cc.added, cc.deleted, cc.previous_path IS NOT NULL AS renamed,
				r.commit AS ncommit, r.path AS npath
			FROM code_changes cc LEFT JOIN ren r ON r.prev = cc.path AND r.at > cc.committed_at
			WHERE cc.repository = $1 ORDER BY cc.commit, cc.path, r.at, r.commit),
		fin(commit, path, name) AS (
			SELECT commit, path, path FROM nx WHERE renamed AND npath IS NULL
			UNION ALL SELECT nx.commit, nx.path, fin.name FROM fin JOIN nx ON nx.renamed AND nx.ncommit = fin.commit AND nx.npath = fin.path),
		named AS (
			SELECT nx.commit, nx.committed_at, COALESCE(fin.name, nx.path) AS path, nx.added, nx.deleted
			FROM nx LEFT JOIN fin ON fin.commit = nx.ncommit AND fin.path = nx.npath)`

// Churn is the top files by added plus deleted lines.
func (s *Store) Churn(ctx context.Context, repository string, from, to time.Time) ([]Entry, error) {
	return s.entries(ctx, `WITH RECURSIVE `+named+`
		SELECT path, sum(added + deleted)::float8, 0 FROM named WHERE committed_at >= $2 AND committed_at < $3
		GROUP BY path HAVING sum(added + deleted) > 0 ORDER BY 2 DESC, path LIMIT `+fmt.Sprint(topN), repository, from, to)
}

// ComplexityMetric is the only metric name the factory reads: a file's row
// of it in the newest measurement stands for the file's length in the
// hotspots.
const ComplexityMetric = "complexity"

// newestMeasurement is the commit of the repository's newest measurement.
const newestMeasurement = `(SELECT commit FROM code_numbers WHERE repository = $1 ORDER BY measured_at DESC, commit LIMIT 1)`

// Hotspots is the first ten rows of hotspots.
func (s *Store) Hotspots(ctx context.Context, repository string, from, to time.Time) ([]Entry, error) {
	return s.hotspots(ctx, repository, from, to, topN)
}

// hotspots is the top files by churn times complexity in the newest
// measurement, else times length today; a file with no length left drops
// out.
func (s *Store) hotspots(ctx context.Context, repository string, from, to time.Time, limit int) ([]Entry, error) {
	return s.entries(ctx, `WITH RECURSIVE `+named+`,
		ch AS (SELECT path, sum(added + deleted) AS churn FROM named WHERE committed_at >= $2 AND committed_at < $3 GROUP BY path),
		len AS (SELECT path, GREATEST(sum(added - deleted), 0) AS n FROM named GROUP BY path),
		cx AS (SELECT path, value FROM code_numbers WHERE repository = $1 AND metric = $4 AND commit = `+newestMeasurement+`)
		SELECT ch.path, (ch.churn * COALESCE(cx.value, len.n))::float8, 0 FROM ch JOIN len USING (path) LEFT JOIN cx USING (path)
		WHERE len.n > 0 AND ch.churn * COALESCE(cx.value, len.n) > 0 ORDER BY 2 DESC, ch.path LIMIT `+fmt.Sprint(limit), repository, from, to, ComplexityMetric)
}

// Together is the first ten rows of together.
func (s *Store) Together(ctx context.Context, repository string, from, to time.Time) ([]Pair, error) {
	return s.together(ctx, repository, from, to, topN)
}

// together is the top pairs of files in different directories that share
// commits, by share and then by shared commits.
func (s *Store) together(ctx context.Context, repository string, from, to time.Time, limit int) ([]Pair, error) {
	rows, err := s.db.QueryContext(ctx, fmt.Sprintf(`WITH RECURSIVE `+named+`,
		f AS (
			SELECT DISTINCT commit, path, `+dirOf+` AS dir FROM named
			WHERE committed_at >= $2 AND committed_at < $3
			AND commit IN (SELECT commit FROM code_changes WHERE repository = $1 AND committed_at >= $2 AND committed_at < $3
				GROUP BY commit HAVING count(*) <= %d)),
		per AS (SELECT path, count(*) AS n FROM f GROUP BY path),
		pairs AS (SELECT a.path AS pa, b.path AS pb, count(*) AS shared FROM f a JOIN f b ON a.commit = b.commit AND a.path < b.path AND a.dir <> b.dir
			GROUP BY 1, 2 HAVING count(*) >= %d)
		SELECT pa, pb, shared, shared::float8 / LEAST(x.n, y.n) AS share FROM pairs JOIN per x ON x.path = pa JOIN per y ON y.path = pb
		ORDER BY share DESC, shared DESC, pa, pb LIMIT %d`, "path", bulkFiles, togetherMin, limit), repository, from, to) // #nosec G201 -- the clauses and limits are codehealth's constants; the values ride $1-$3
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Pair
	for rows.Next() {
		var p Pair
		if err := rows.Scan(&p.A, &p.B, &p.Shared, &p.Share); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// AlertsReverts is the first ten rows of alertsReverts.
func (s *Store) AlertsReverts(ctx context.Context, repository string, from, to time.Time) ([]Entry, error) {
	return s.alertsReverts(ctx, repository, from, to, topN)
}

// alertsReverts is the top directories by alerts whose fixing card merged
// in the span plus cards reverted in it, each in its card's directory.
func (s *Store) alertsReverts(ctx context.Context, repository string, from, to time.Time, limit int) ([]Entry, error) {
	return s.entries(ctx, `WITH d AS (`+cardDirs(`(t.finished_at >= $2 AND t.finished_at < $3) OR (t.reverted_at >= $2 AND t.reverted_at < $3)`)+`)
		SELECT d.dir, count(*)::float8, 0 FROM d JOIN (
			SELECT id FROM (`+alertFixes+`) x WHERE x.at >= $2 AND x.at < $3
			UNION ALL SELECT t.id FROM tasks t WHERE t.repository = $1 AND t.reverted_at >= $2 AND t.reverted_at < $3) e ON e.id = d.id
		GROUP BY d.dir ORDER BY 2 DESC, 1 LIMIT `+fmt.Sprint(limit), repository, from, to)
}

// CostByDir is the first ten rows of costByDir.
func (s *Store) CostByDir(ctx context.Context, repository string, from, to time.Time) ([]Entry, error) {
	return s.costByDir(ctx, repository, from, to, topN)
}

// costByDir is the median cost in EUR of the cards merged in the span, by
// the card's directory, for the directories with enough cards.
func (s *Store) costByDir(ctx context.Context, repository string, from, to time.Time, limit int) ([]Entry, error) {
	return s.entries(ctx, `WITH d AS (`+cardDirs(merged)+`)
		SELECT dir, percentile_cont(0.5) WITHIN GROUP (ORDER BY `+fmt.Sprintf(cost, "d.id")+`)::float8, count(*)::int FROM d
		GROUP BY dir HAVING count(*) >= `+fmt.Sprint(costMinCards)+` ORDER BY 2 DESC, dir LIMIT `+fmt.Sprint(limit), repository, from, to)
}

// FailedChecksByDir is the first ten rows of failedByDir.
func (s *Store) FailedChecksByDir(ctx context.Context, repository string, from, to time.Time) ([]Entry, error) {
	return s.failedByDir(ctx, repository, from, to, topN)
}

// failedByDir is the failed check runs of the cards merged in the
// span, by the card's directory.
func (s *Store) failedByDir(ctx context.Context, repository string, from, to time.Time, limit int) ([]Entry, error) {
	return s.entries(ctx, `WITH d AS (`+cardDirs(merged)+`)
		SELECT d.dir, count(*)::float8, 0 FROM d JOIN events e ON e.task_id = d.id AND e.kind = 'checks' AND e.detail->>'state' = 'failure'
		GROUP BY d.dir ORDER BY 2 DESC, 1 LIMIT `+fmt.Sprint(limit), repository, from, to)
}

// Growth is the added lines less the deleted lines of every commit.
func (s *Store) Growth(ctx context.Context, repository string, from, to time.Time) (float64, error) {
	var g float64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(sum(added - deleted), 0)::float8 FROM code_changes
		WHERE repository = $1 AND committed_at >= $2 AND committed_at < $3`, repository, from, to).Scan(&g)
	return g, err
}

// Totals counts the cards merged in the span, the alerts they fixed
// plus the cards reverted in it, the failed check runs of the merged
// cards, and the median cost of a merged card.
func (s *Store) Totals(ctx context.Context, repository string, from, to time.Time) (Totals, error) {
	var t Totals
	var med sql.NullFloat64
	err := s.db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM tasks t WHERE `+cardsOf+` AND `+merged+`),
		(SELECT count(*) FROM (`+alertFixes+`) x JOIN tasks t ON t.id = x.id WHERE `+cardsOf+` AND x.at >= $2 AND x.at < $3)
			+ (SELECT count(*) FROM tasks t WHERE `+cardsOf+` AND t.reverted_at >= $2 AND t.reverted_at < $3),
		(SELECT count(*) FROM events e JOIN tasks t ON t.id = e.task_id WHERE `+cardsOf+` AND `+merged+` AND e.kind = 'checks' AND e.detail->>'state' = 'failure'),
		(SELECT percentile_cont(0.5) WITHIN GROUP (ORDER BY `+fmt.Sprintf(cost, "t.id")+`) FROM tasks t WHERE `+cardsOf+` AND `+merged+`)`,
		repository, from, to).Scan(&t.Cards, &t.Defects, &t.Failed, &med) // #nosec G202 -- cardsOf, merged, alertFixes and cost are the package's constants
	t.MedianCost, t.HasCost = med.Float64, med.Valid
	return t, err
}

// Length is the length in lines today of one path: 0 for a path that is no
// file now.
func (s *Store) Length(ctx context.Context, repository, path string) (int, error) {
	var n sql.NullInt64
	err := s.db.QueryRowContext(ctx, `WITH RECURSIVE `+named+` SELECT GREATEST(sum(added - deleted), 0) FROM named WHERE path = $2`, repository, path).Scan(&n)
	return int(n.Int64), err
}

// Series is one project-wide metric of the newest measurement and its last
// value at the end of each of seven spans, nil where none was measured yet.
// Prev is the value a report sets for the move it shows, nil for none.
type Series struct {
	Metric string      `json:"metric"`
	Value  float64     `json:"value"`
	Unit   string      `json:"unit"`
	Better string      `json:"better"`
	Prev   *float64    `json:"prev"`
	Weeks  [7]*float64 `json:"weeks"`
}

// ProjectPath is the path of a project-wide number.
const ProjectPath = "."

// Newest is the project-wide rows of the repository's newest measurement,
// by metric name.
func (s *Store) Newest(ctx context.Context, repository string) ([]Series, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT metric, value, unit, better FROM code_numbers
		WHERE repository = $1 AND path = $2 AND commit = `+newestMeasurement+` ORDER BY metric`, repository, ProjectPath)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Series
	for rows.Next() {
		var n Series
		if err := rows.Scan(&n.Metric, &n.Value, &n.Unit, &n.Better); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// Numbers is the project-wide rows of the repository's newest measurement
// by metric name, each with its last value at or before each of ends.
func (s *Store) Numbers(ctx context.Context, repository string, ends [7]time.Time) ([]Series, error) {
	out, err := s.Newest(ctx, repository)
	if err != nil {
		return nil, err
	}
	at := map[string]int{}
	for i, n := range out {
		at[n.Metric] = i
	}
	for k, end := range ends {
		if err := s.lastAt(ctx, repository, end, func(metric string, v float64) {
			if i, ok := at[metric]; ok {
				out[i].Weeks[k] = &v
			}
		}); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// lastAt calls set with the last project-wide value at or before end of
// each metric measured by then.
func (s *Store) lastAt(ctx context.Context, repository string, end time.Time, set func(metric string, v float64)) error {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT ON (metric) metric, value FROM code_numbers
		WHERE repository = $1 AND path = $2 AND measured_at <= $3 ORDER BY metric, measured_at DESC`, repository, ProjectPath, end)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var metric string
		var v float64
		if err := rows.Scan(&metric, &v); err != nil {
			return err
		}
		set(metric, v)
	}
	return rows.Err()
}
