package codehealth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

// The three project values the factory computes itself, each lower is
// better, over the 28 days before a point in time.
const (
	AlertsRevertsName = "alerts_reverts"
	CostName          = "cost"
	FailedChecksName  = "failed_checks"
	// UnusedMetric is the measured number of declarations that nothing uses.
	UnusedMetric = "unused_candidates"
	wherePlaces  = 5
	hotspotsPer  = 3
)

// Review is a code review that was filed as a card: the point in time, the
// card and every number examined.
type Review struct {
	At      time.Time
	TaskID  string
	Numbers []Verdict
}

// LastReview is the newest review of the repository.
func (s *Store) LastReview(ctx context.Context, repository string) (Review, bool, error) {
	var r Review
	var raw []byte
	var task sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT reviewed_at, task_id, numbers FROM code_reviews WHERE repository = $1 ORDER BY reviewed_at DESC LIMIT 1`,
		repository).Scan(&r.At, &task, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return Review{}, false, nil
	}
	if err != nil {
		return Review{}, false, err
	}
	r.TaskID = task.String
	return r, true, json.Unmarshal(raw, &r.Numbers)
}

// AddReview stores a filed review.
func (s *Store) AddReview(ctx context.Context, repository string, r Review) error {
	raw, err := json.Marshal(r.Numbers)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO code_reviews (repository, reviewed_at, task_id, numbers) VALUES ($1, $2, NULLIF($3, ''), $4)`,
		repository, r.At, r.TaskID, raw)
	return err
}

// history reads the values of the examined numbers at points in time, each
// point once. A failed read leaves the point empty and is kept in err.
type history struct {
	s       *Store
	ctx     context.Context
	repo    string
	project []string
	cache   map[int64]point
	err     error
}

// point is the values at a point in time and, for the project values, the
// events and cards behind each (Examined.Count).
type point struct {
	values map[string]float64
	events map[string]int
	cards  int
}

func (h *history) at(t time.Time) point {
	if p, ok := h.cache[t.Unix()]; ok {
		return p
	}
	p := point{values: map[string]float64{}}
	h.cache[t.Unix()] = p
	m := p.values
	if h.err != nil {
		return p
	}
	if h.err = h.s.lastAt(h.ctx, h.repo, t, func(metric string, v float64) { m[metric] = v }); h.err != nil || len(h.project) == 0 {
		return p
	}
	tot, err := h.s.Totals(h.ctx, h.repo, t.Add(-StatsWindow), t)
	if h.err = err; err != nil {
		return p
	}
	if tot.Cards > 0 {
		m[AlertsRevertsName] = float64(tot.Defects) / float64(tot.Cards) * 100
		m[FailedChecksName] = float64(tot.Failed) / float64(tot.Cards)
	}
	if tot.HasCost {
		m[CostName] = tot.MedianCost
	}
	p.events = map[string]int{AlertsRevertsName: tot.Defects, FailedChecksName: tot.Failed, CostName: tot.Cards}
	p.cards = tot.Cards
	h.cache[t.Unix()] = p
	return p
}

// Examined are the numbers the comparison looks at: the three project
// values and every project-wide measured number whose better is lower or
// higher, only those named in starts when it names any. Their values are
// read when asked; the returned function gives the first read that failed.
func (s *Store) Examined(ctx context.Context, repository string, starts []string) ([]Examined, func() error, error) {
	newest, err := s.Newest(ctx, repository)
	if err != nil {
		return nil, nil, err
	}
	h := &history{s: s, ctx: ctx, repo: repository, cache: map[int64]point{}}
	var out []Examined
	add := func(name, unit, better string) bool {
		if len(starts) > 0 && !slices.Contains(starts, name) {
			return false
		}
		out = append(out, Examined{Name: name, Unit: unit, Better: better, At: func(t time.Time) (float64, bool) {
			v, ok := h.at(t).values[name]
			return v, ok
		}})
		return true
	}
	for _, p := range [][2]string{{AlertsRevertsName, "per 100 cards"}, {CostName, "EUR"}, {FailedChecksName, "per card"}} {
		if add(p[0], p[1], "lower") {
			h.project = append(h.project, p[0])
			out[len(out)-1].Count = func(t time.Time) (events, cards int) { return h.at(t).events[p[0]], h.at(t).cards }
		}
	}
	for _, n := range newest {
		if n.Better == "lower" || n.Better == "higher" {
			add(n.Metric, n.Unit, n.Better)
		}
	}
	return out, func() error { return h.err }, nil
}

// inDir says whether file is below dir, "" being the files of the root.
func inDir(file, dir string) bool {
	if dir == "" {
		return !strings.Contains(file, "/")
	}
	return strings.HasPrefix(file, dir+"/")
}

// The commit of the newest measurement at or before $2, and before $3.
const (
	measurementNow  = `(SELECT commit FROM code_numbers WHERE repository = $1 AND measured_at <= $2 ORDER BY measured_at DESC, commit LIMIT 1)`
	measurementBase = `(SELECT commit FROM code_numbers WHERE repository = $1 AND measured_at <= $3 ORDER BY measured_at DESC, commit LIMIT 1)`
)

// Rises are the up to five places whose value of the measured metric moved
// most in the bad direction between the measurement at base and the one at
// now, a place being a path of the metric's rows that is a file of the
// history or holds one.
func (s *Store) Rises(ctx context.Context, repository, metric, better string, base, now time.Time) ([]string, error) {
	sign := 1.0
	if better == "higher" {
		sign = -1
	}
	return s.names(ctx, `SELECT n.path FROM code_numbers n
		LEFT JOIN code_numbers b ON b.repository = $1 AND b.commit = `+measurementBase+` AND b.metric = n.metric AND b.path = n.path
		WHERE n.repository = $1 AND n.metric = $4 AND n.commit = `+measurementNow+` AND n.path <> $6
			AND EXISTS (SELECT 1 FROM code_changes c WHERE c.repository = $1 AND (c.path = n.path OR starts_with(c.path, n.path || '/')))
			AND (n.value - COALESCE(b.value, 0)) * $5 > 0
		ORDER BY (n.value - COALESCE(b.value, 0)) * $5 DESC, n.path LIMIT 5`, repository, now, base, metric, sign, ProjectPath)
}

func (s *Store) names(ctx context.Context, query string, args ...any) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// Carriers are the up to five directories that carry a project value most
// over the 28 days before now: the top of the query of the same name.
func (s *Store) Carriers(ctx context.Context, repository, name string, now time.Time) ([]string, error) {
	from := now.Add(-StatsWindow)
	var list []Entry
	var err error
	switch name {
	case AlertsRevertsName:
		list, err = s.alertsReverts(ctx, repository, from, now, wherePlaces)
	case CostName:
		list, err = s.costByDir(ctx, repository, from, now, wherePlaces)
	case FailedChecksName:
		list, err = s.failedByDir(ctx, repository, from, now, wherePlaces)
	}
	dirs := make([]string, len(list))
	for i, e := range list {
		dirs[i] = e.Name
	}
	return dirs, err
}

// DirFacts reads what each place, a directory (the root is "") or a file,
// costs over the 28 days before now. A file is its own hotspot.
func (s *Store) DirFacts(ctx context.Context, repository string, dirs []string, now time.Time) (map[string]DirFacts, error) {
	from := now.Add(-StatsWindow)
	alerts, err := s.alertsReverts(ctx, repository, from, now, allRows)
	if err != nil {
		return nil, err
	}
	costs, err := s.costByDir(ctx, repository, from, now, allRows)
	if err != nil {
		return nil, err
	}
	failed, err := s.failedByDir(ctx, repository, from, now, allRows)
	if err != nil {
		return nil, err
	}
	hot, err := s.hotspots(ctx, repository, from, now, allRows)
	if err != nil {
		return nil, err
	}
	out := map[string]DirFacts{}
	for _, d := range dirs {
		var f DirFacts
		if e, r := rankOf(alerts, d); r > 0 {
			f.AlertsReverts = e.Value
		}
		if e, r := rankOf(costs, d); r > 0 {
			f.MedianCost, f.HasCost = e.Value, true
		}
		if e, r := rankOf(failed, d); r > 0 {
			f.Failed = e.Value
		}
		for _, h := range hot {
			if (h.Name == d || inDir(h.Name, d)) && len(f.Hotspots) < hotspotsPer {
				f.Hotspots = append(f.Hotspots, h.Name)
			}
		}
		out[d] = f
	}
	return out, nil
}

// Unused is the unused_candidates value of each of the directories (the
// root is "") that has one in the newest measurement at or before now.
func (s *Store) Unused(ctx context.Context, repository string, dirs []string, now time.Time) (map[string]float64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT path, value FROM code_numbers WHERE repository = $1 AND metric = $3 AND commit = `+measurementNow, repository, now, UnusedMetric)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]float64{}
	for rows.Next() {
		var p string
		var v float64
		if err := rows.Scan(&p, &v); err != nil {
			return nil, err
		}
		if p == ProjectPath {
			p = ""
		}
		if slices.Contains(dirs, p) {
			out[p] = v
		}
	}
	return out, rows.Err()
}
