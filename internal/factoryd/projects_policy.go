package factoryd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// PolicyStore holds the loaded configuration versions, the holds and the
// cost ledger.
type PolicyStore interface {
	// RecordPolicy stores tree under commit unless known and activates it.
	RecordPolicy(ctx context.Context, commit string, tree policy.Tree) (policy.Version, bool, error)
	// CurrentPolicy is the version in force, false when none was ever
	// loaded.
	CurrentPolicy(ctx context.Context) (policy.Version, bool, error)
	// PolicyVersion is version id, the one a task pinned.
	PolicyVersion(ctx context.Context, id int64) (policy.Version, bool, error)
	// Costs is the ledger from day from to day to (UTC days, both
	// included): per-day totals by kind and per-task totals with their
	// lines.
	Costs(ctx context.Context, from, to time.Time) (policy.Costs, error)
	// SweepHolds books the holds whose caller never released them.
	SweepHolds(ctx context.Context) (int, error)
	// OpenCardsByTrack are the open agent cards with their tracks.
	OpenCardsByTrack(ctx context.Context) ([]OpenCard, error)
}

// OpenCard is an open agent card: the project its repository belongs to,
// its track, the process it follows and its issue.
type OpenCard struct {
	// Project is the project whose file names the card's repository,
	// Track the track the card sits on and Process the process the card
	// follows, its own or its project's.
	Project, Track, Process string
	// Issue is the card's issue number.
	Issue int64
}

// ConfigSource reads the configuration tree: the head commit
// of its branch, and the tree's files at a commit keyed by their path
// relative to the tree's directory, schema/ left out.
type ConfigSource interface {
	// Head is the head commit of the tree's branch.
	Head(ctx context.Context) (string, error)
	// Files is the tree's files at commit, keyed by their path relative
	// to the tree's directory, schema/ left out.
	Files(ctx context.Context, commit string) (map[string][]byte, error)
}

// PolicyLoader turns commits of the configuration tree into versions: each
// new valid tree becomes an immutable row and the version in force; an
// invalid one is logged and raised (Rejected), and the previous version
// stays in force. A version must let the agent capability classes call
// every model of the ladder (LadderModels), else a task would be refused
// mid-run.
type PolicyLoader struct {
	// Source reads the configuration tree the loader watches.
	Source ConfigSource
	// Store holds the loader's versions, holds and ledger.
	Store PolicyStore
	// LadderModels are the ladder's models every agent class must allow.
	LadderModels []string
	// Rejected raises a refused commit, once per commit: the loader asks
	// again at the next poll while it fails. nil: logged only.
	Rejected func(ctx context.Context, commit string, reason error, current policy.Version, loaded bool) error
	// Loaded settles a loaded head once (the open rejections close): the
	// loader asks again at the next poll while it fails. nil: nothing.
	Loaded func(ctx context.Context, v policy.Version) error
	// Wake runs once per loaded head, after Loaded (the cap waits learn of
	// the new version), why naming the version. A failure leaves the head
	// unsettled: both run again at the next poll. nil: nothing.
	Wake func(ctx context.Context, why string) error
	// ReadFailing raises readFailureStreak failed reads in a row, once a
	// streak. nil: logged only.
	ReadFailing func(ctx context.Context, err error) error

	mu      sync.Mutex     // guards every field below
	current policy.Version // the version in force
	loaded  bool           // whether a valid version was ever loaded
	seen    string         // the commit last handled, valid or not
	settled string         // the loaded commit Loaded and Wake last succeeded for
	failed  int            // failed reads in a row
	// held is the valid head open cards refused, its tree and the lines it
	// was refused with: judged again at each call without a second read
	held string
	// heldTree is the held head's tree, judged again without a second
	// read.
	heldTree policy.Tree
	// heldLines is the lines the held head was refused with.
	heldLines string
}

// readFailureStreak is how many failed reads in a row, polled every 30 s,
// raise an alert: about five minutes of a factory deaf to its
// configuration.
const readFailureStreak = 10

// readFailed counts a failed read and raises the streak once.
func (l *PolicyLoader) readFailed(ctx context.Context, what string, err error) error {
	log.Printf("config: %s: %v", what, err)
	l.mu.Lock()
	l.failed++
	raise := l.failed == readFailureStreak
	l.mu.Unlock()
	if raise && l.ReadFailing != nil {
		if rerr := l.ReadFailing(ctx, err); rerr != nil {
			log.Printf("config: raise %d failed reads: %v", readFailureStreak, rerr)
			l.mu.Lock()
			l.failed--
			l.mu.Unlock()
		}
	}
	return err
}

// Boot makes the stored current version current, then loads the head. It
// fails only when no valid version exists at all. The stored version is
// validated again: one written under an older schema or older profiles is
// not a valid version for this binary.
func (l *PolicyLoader) Boot(ctx context.Context) error {
	v, ok, err := l.Store.CurrentPolicy(ctx)
	if err != nil {
		return fmt.Errorf("read current policy: %w", err)
	}
	if ok {
		err := v.Validate()
		if err == nil {
			err = errors.Join(fitsLadder(v.Tree, l.LadderModels), fitsProfiles(v.Tree))
		}
		if err != nil {
			log.Printf("CONFIG REJECTED: stored version %d (commit %s): %v", v.ID, v.Commit, err)
			ok = false
		} else {
			l.mu.Lock()
			l.current, l.loaded = v, true
			l.mu.Unlock()
		}
	}
	if err := l.Load(ctx); err != nil && !ok {
		return fmt.Errorf("no valid configuration version: %w", err)
	}
	return nil
}

// Load reads the head commit and records its tree if the commit changed
// since the last call. It logs every failure itself; a failure to read is
// tried again at the next call, a refused tree is not, unless open cards on
// a track it drops refused it (CheckOpenTracks): that head's tree is kept and
// its cards read again at each call, logged and raised only when the lines
// change.
func (l *PolicyLoader) Load(ctx context.Context) error {
	head, err := l.Source.Head(ctx)
	if err != nil {
		return l.readFailed(ctx, "read the head", err)
	}
	l.mu.Lock()
	seen, cur, loaded := l.seen, l.current, l.loaded
	held, heldTree, heldLines := l.held, l.heldTree, l.heldLines
	l.failed = 0
	l.mu.Unlock()
	if head == seen {
		return l.settle(ctx, head)
	}
	var tree policy.Tree
	if head == held {
		tree = heldTree
	} else {
		files, err := l.Source.Files(ctx, head)
		if err != nil {
			return l.readFailed(ctx, "read commit "+head, err)
		}
		tree, err = CheckTree(files, l.LadderModels)
		if err != nil {
			if l.reject(ctx, head, err, cur, loaded) {
				l.mu.Lock()
				l.seen = head
				l.mu.Unlock()
			}
			return err
		}
	}
	cards, err := l.Store.OpenCardsByTrack(ctx)
	if err != nil {
		log.Printf("config: commit %s: open cards per track: %v", head, err)
		return fmt.Errorf("open cards per track: %w", err)
	}
	if lines := CheckOpenTracks(tree, cards); len(lines) > 0 {
		err := errors.New(strings.Join(lines, "\n"))
		if head == held && err.Error() == heldLines {
			return err
		}
		if l.reject(ctx, head, err, cur, loaded) {
			l.mu.Lock()
			l.held, l.heldTree, l.heldLines = head, tree, err.Error()
			l.mu.Unlock()
		}
		return err
	}
	v, inserted, err := l.Store.RecordPolicy(ctx, head, tree)
	if err != nil {
		log.Printf("config: record commit %s: %v", head, err)
		return fmt.Errorf("record policy: %w", err)
	}
	l.mu.Lock()
	l.current, l.loaded, l.seen = v, true, head
	l.held, l.heldTree, l.heldLines = "", policy.Tree{}, ""
	l.mu.Unlock()
	how := "loaded"
	if !inserted {
		how = "current (commit known)"
	}
	log.Printf("config: version %d %s, commit %s", v.ID, how, v.Commit)
	return l.settle(ctx, head)
}

// reject logs head refused for reason and raises it, and reports whether
// the raise took. A tree refused on its own is not judged again; one open
// cards refused is (Load keeps it as held).
func (l *PolicyLoader) reject(ctx context.Context, head string, reason error, cur policy.Version, loaded bool) bool {
	stays := "no version is current"
	if loaded {
		stays = fmt.Sprintf("version %d (commit %s) stays current", cur.ID, cur.Commit)
	}
	log.Printf("CONFIG REJECTED: commit %s: %v; %s", head, reason, stays)
	if l.Rejected != nil {
		if err := l.Rejected(ctx, head, reason, cur, loaded); err != nil {
			log.Printf("config: raise the rejection of commit %s: %v", head, err)
			return false
		}
	}
	return true
}

// settle runs Loaded and then Wake once for head when head is the version in
// force.
func (l *PolicyLoader) settle(ctx context.Context, head string) error {
	l.mu.Lock()
	cur, done := l.current, l.settled == head
	l.mu.Unlock()
	if done || cur.Commit != head {
		return nil
	}
	if l.Loaded != nil {
		if err := l.Loaded(ctx, cur); err != nil {
			log.Printf("config: settle commit %s: %v", head, err)
			return err
		}
	}
	if l.Wake != nil {
		if err := l.Wake(ctx, fmt.Sprintf("config: version %d loaded", cur.ID)); err != nil {
			log.Printf("config: wake the cap waits for commit %s: %v", head, err)
			return err
		}
	}
	l.mu.Lock()
	l.settled = head
	l.mu.Unlock()
	return nil
}

// Watch loads the head every interval.
func (l *PolicyLoader) Watch(ctx context.Context, every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			l.Load(ctx) // #nosec G104 -- Load logs every failure itself
		}
	}
}

// Current is the version in force; Boot guarantees there is one.
func (l *PolicyLoader) Current() policy.Version {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.current
}

// Budget is the current version's budget block.
func (l *PolicyLoader) Budget() policy.Budget { return l.Current().Document.Budget }

// CheckTree is the loader's whole judgement of a tree's files, which
// `factoryd config check` runs too: policy.ParseTree, every class a track
// names must allow every model of the ladder, else a task would be refused
// mid-run, and every project's steps must fit their profiles
// (prompts.CheckStepChange), else its sessions could not start.
func CheckTree(files map[string][]byte, ladder []string) (policy.Tree, error) {
	tree, err := policy.ParseTree(files)
	if err != nil {
		return policy.Tree{}, err
	}
	if err := errors.Join(fitsLadder(tree, ladder), fitsProfiles(tree)); err != nil {
		return policy.Tree{}, err
	}
	return tree, nil
}

// fitsProfiles holds every project's steps against the profiles, one line
// per step that does not fit, prefixed with the project's file.
func fitsProfiles(t policy.Tree) error {
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(t.Projects)) {
		steps := t.Projects[name].Steps
		for _, step := range slices.Sorted(maps.Keys(steps)) {
			if err := prompts.CheckStepChange(step, steps[step]); err != nil {
				errs = append(errs, policy.InFile(policy.ProjectFile(name), fmt.Errorf("steps: %w", err)))
			}
		}
	}
	return errors.Join(errs...)
}

// CheckProjectFile judges a new project's file the loader's way before the
// console files it (stage11-design.md section 5): files is the tree at
// infra's head, file becomes projects/<name>.yaml, and CheckChange judges.
func CheckProjectFile(files map[string][]byte, name string, file []byte, ladder []string) error {
	path := policy.ProjectFile(name)
	if _, ok := files[path]; ok {
		return fmt.Errorf("%s: the file exists at infra's head: the project is there already", path)
	}
	return CheckChange(files, map[string][]byte{path: file}, ladder)
}

// CheckChange judges a change of the tree the loader's way before the
// console commits it: files is the tree at infra's head, changes maps a
// path to its new content, nil deleting the file, and CheckTree judges.
func CheckChange(files, changes map[string][]byte, ladder []string) error {
	tree := maps.Clone(files)
	for path, b := range changes {
		if b == nil {
			delete(tree, path)
		} else {
			tree[path] = b
		}
	}
	_, err := CheckTree(tree, ladder)
	return err
}

// CheckOpenTracks is the loader's one judgement the tree alone cannot make
// (D1, D1b): no open card may sit on a track that the process its project
// follows in tree lacks. One line per project and track, on the process
// file when the card's own process lost the track, else on the project
// file.
func CheckOpenTracks(tree policy.Tree, cards []OpenCard) []string {
	type key struct {
		project, track, process string
		moved                   bool
	}
	held := map[key][]int64{}
	for _, c := range cards {
		pc, ok := tree.Projects[c.Project]
		if !ok || pc.Process == "" {
			continue
		}
		if _, ok := tree.Processes[pc.Process].Tracks.Track(c.Track); ok {
			continue
		}
		k := key{c.Project, c.Track, pc.Process, c.Process != "" && c.Process != pc.Process}
		held[k] = append(held[k], c.Issue)
	}
	var lines []string
	for k, issues := range held {
		slices.Sort(issues)
		count := fmt.Sprintf("%d open card", len(issues))
		if len(issues) > 1 {
			count += "s"
		}
		if k.moved {
			lines = append(lines, fmt.Sprintf("%s: process %s has no track %s, which holds %s of project %s (%s); close them first",
				policy.ProjectFile(k.project), k.process, k.track, count, k.project, issueRefs(issues)))
			continue
		}
		lines = append(lines, fmt.Sprintf("%s: tracks: track %s is gone from process %s, which project %s follows: it holds %s (%s); close them first",
			policy.ProcessFile(k.process), k.track, k.process, k.project, count, issueRefs(issues)))
	}
	slices.Sort(lines)
	return lines
}

// fitsLadder holds every class a track of any process names against the
// ladder, one line per class and missing model.
func fitsLadder(t policy.Tree, ladder []string) error {
	var errs []error
	seen := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(t.Processes)) {
		for _, track := range policy.TrackNames {
			tr, ok := t.Processes[name].Tracks.Track(track)
			for _, m := range ladder {
				if !ok || tr.Class == "" || seen[tr.Class+" "+m] || t.Document.AllowsModel([]string{tr.Class}, m) {
					continue
				}
				seen[tr.Class+" "+m] = true
				errs = append(errs, fmt.Errorf("%s: capability class %q does not allow the ladder model %q (track %s of %s starts it)",
					policy.FilePolicy, tr.Class, m, track, policy.ProcessFile(name)))
			}
		}
	}
	return errors.Join(errs...)
}

// ForgejoConfig is the configuration tree in Forgejo: directory Dir of
// Repo's Branch, read with Token, a read-only token that reaches Repo only.
type ForgejoConfig struct {
	// Forgejo is the Forgejo the tree's repository lives on.
	Forgejo *forge.Forgejo
	// Token reads the tree's repository: a read-only token that reaches
	// Repo only.
	Token string
	// Repo holds the configuration tree in directory Dir.
	Repo kernel.Repo
	// Branch is the branch the loader watches, whose head it loads.
	Branch string
	// Dir is the tree's directory in Repo, the paths Files answers
	// relative to.
	Dir string
}

// call is one GET of Repo's API under path with Token, the read-only
// token that reaches Repo only.
func (c *ForgejoConfig) call(ctx context.Context, path string) ([]byte, error) {
	return c.Forgejo.TokenCall(c.Token)(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%s/%s/%s", c.Repo.Owner, c.Repo.Name, path), nil, http.StatusOK)
}

// PullRequest reads Repo's pull request number: open, closed or merged.
func (c *ForgejoConfig) PullRequest(ctx context.Context, number int64) (forge.PullRequestRef, error) {
	return c.Forgejo.As("", c.Token).PullRequestState(ctx, c.Repo.Owner, c.Repo.Name, number)
}

// Holds reports whether Branch's head holds file path of Dir.
func (c *ForgejoConfig) Holds(ctx context.Context, path string) (bool, error) {
	_, err := c.call(ctx, "contents/"+c.Dir+"/"+path+"?ref="+url.QueryEscape(c.Branch))
	if errors.Is(err, kernel.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// Head is ConfigSource.Head: Branch's head commit.
func (c *ForgejoConfig) Head(ctx context.Context) (string, error) {
	body, err := c.call(ctx, "branches/"+url.PathEscape(c.Branch))
	if err != nil {
		return "", err
	}
	var res struct {
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	if err := json.Unmarshal(body, &res); err != nil || res.Commit.ID == "" {
		return "", fmt.Errorf("forgejo branch %s of %s: no head commit (%v)", c.Branch, c.Repo, err)
	}
	return res.Commit.ID, nil
}

// Files lists Dir's tree at commit and reads each file below it, schema/
// left out.
func (c *ForgejoConfig) Files(ctx context.Context, commit string) (map[string][]byte, error) {
	dir, err := c.tree(ctx, commit, false)
	if err != nil {
		return nil, err
	}
	sha := ""
	for _, e := range dir {
		if e.Path == c.Dir && e.Type == "tree" {
			sha = e.SHA
		}
	}
	if sha == "" {
		return nil, fmt.Errorf("commit %s of %s has no directory %s/", commit, c.Repo, c.Dir)
	}
	entries, err := c.tree(ctx, sha, true)
	if err != nil {
		return nil, err
	}
	var blobs []treeEntry
	for _, e := range entries {
		switch {
		case e.Type == "tree" || strings.HasPrefix(e.Path, policy.DirSchema+"/"):
		case e.Type != "blob" || e.Mode != "100644" && e.Mode != "100755":
			return nil, fmt.Errorf("%s: the tree holds regular files only", e.Path)
		default:
			blobs = append(blobs, e)
		}
	}
	files := map[string][]byte{}
	for _, e := range blobs {
		b, err := c.File(ctx, commit, e.Path)
		if err != nil {
			return nil, err
		}
		files[e.Path] = b
	}
	return files, nil
}

// File reads name, relative to Dir, at commit.
func (c *ForgejoConfig) File(ctx context.Context, commit, name string) ([]byte, error) {
	return c.RepoFile(ctx, commit, c.Dir+"/"+name)
}

// RepoFile reads path of Repo, from its root, at commit.
func (c *ForgejoConfig) RepoFile(ctx context.Context, commit, path string) ([]byte, error) {
	var segs []string
	for _, seg := range strings.Split(path, "/") {
		segs = append(segs, url.PathEscape(seg))
	}
	return c.call(ctx, "raw/"+strings.Join(segs, "/")+"?ref="+url.QueryEscape(commit))
}

// treeEntry is one entry of a Forgejo git tree answer: its path, its
// type (blob or tree), its mode and its sha.
type treeEntry struct {
	// Path is the entry's path in the tree.
	Path string `json:"path"`
	// Type is blob or tree.
	Type string `json:"type"`
	// Mode is the entry's git mode, 100644 or 100755 of a regular file.
	Mode string `json:"mode"`
	// SHA is the entry's object id, a subtree's or a blob's.
	SHA string `json:"sha"`
}

// tree is one page of up to 1000 entries of tree sha; a bigger tree is an
// error, the configuration is a handful of files.
func (c *ForgejoConfig) tree(ctx context.Context, sha string, recursive bool) ([]treeEntry, error) {
	q := url.Values{"per_page": {"1000"}, "recursive": {fmt.Sprint(recursive)}}
	body, err := c.call(ctx, "git/trees/"+url.PathEscape(sha)+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	var res struct {
		TotalCount int         `json:"total_count"`
		Truncated  bool        `json:"truncated"`
		Tree       []treeEntry `json:"tree"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, fmt.Errorf("forgejo tree %s of %s: %w", sha, c.Repo, err)
	}
	if res.Truncated || res.TotalCount > len(res.Tree) {
		return nil, fmt.Errorf("forgejo tree %s of %s: %d entries, more than one page", sha, c.Repo, res.TotalCount)
	}
	return res.Tree, nil
}

// SweepLoop books expired holds every interval until ctx ends.
func SweepLoop(ctx context.Context, store PolicyStore, every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			n, err := store.SweepHolds(ctx)
			if err != nil {
				log.Printf("sweep holds: %v", err)
			}
			if n > 0 {
				log.Printf("sweep holds: booked %d expired holds at their full amount", n)
			}
		}
	}
}

// PolicyHandler serves GET /policy: the version in force, its whole tree.
func PolicyHandler(store PolicyStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v, ok, err := store.CurrentPolicy(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if !ok {
			http.Error(w, "no policy version loaded", http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, v)
	}
}

// maxCostDays bounds one GET /costs range.
const maxCostDays = 366

// CostsHandler serves GET /costs?from=YYYY-MM-DD&to=YYYY-MM-DD (UTC days,
// both included, each defaulting to today): per-day totals by kind and
// per-task totals with their lines (kind and ref) from the ledger.
func CostsHandler(store PolicyStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		today := time.Now().UTC().Format(policy.DateLayout)
		day := func(name string) (time.Time, error) {
			v := r.URL.Query().Get(name)
			if v == "" {
				v = today
			}
			t, err := time.Parse(policy.DateLayout, v)
			if err != nil {
				return t, fmt.Errorf("%s: want YYYY-MM-DD", name)
			}
			return t, nil
		}
		from, err := day("from")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		to, err := day("to")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if to.Before(from) || to.Sub(from) > maxCostDays*24*time.Hour {
			http.Error(w, fmt.Sprintf("want from <= to, at most %d days apart", maxCostDays), http.StatusBadRequest)
			return
		}
		c, err := store.Costs(r.Context(), from, to)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, c)
	}
}

// writeJSON answers one API request with v as JSON, best effort.
func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v) // #nosec G104 -- best-effort response write
}

// the PGStore side of PolicyStore

// projectsStore is the projects part's store: its SQL on the base's pool.
type projectsStore struct{ *storeBase }

// RecordPolicy is PolicyStore.RecordPolicy (policy.Record): tree stored
// under commit unless known, then activated.
func (s *projectsStore) RecordPolicy(ctx context.Context, commit string, tree policy.Tree) (policy.Version, bool, error) {
	return policy.Record(ctx, s.db, commit, tree)
}

// OpenCardsByTrack reads every open agent card with its track; its
// project is the one whose file in force names its repository, a card of
// no project is left out, and a card with no process of its own follows
// its project's in force.
func (s *projectsStore) OpenCardsByTrack(ctx context.Context) ([]OpenCard, error) {
	ps, err := s.Projects(ctx)
	if err != nil {
		return nil, err
	}
	project := map[string]kernel.Project{}
	for _, p := range ps {
		if p.File {
			project[p.Repository] = p
		}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT repository, track, COALESCE(process, ''), issue_number FROM tasks
		WHERE kind = 'agent' AND status NOT IN ('done', 'failed', 'closed') ORDER BY issue_number`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cards []OpenCard
	for rows.Next() {
		var repository string
		var c OpenCard
		if err := rows.Scan(&repository, &c.Track, &c.Process, &c.Issue); err != nil {
			return nil, err
		}
		p, ok := project[repository]
		if !ok {
			continue
		}
		c.Project, c.Process = p.Name, cmp.Or(c.Process, p.Process)
		cards = append(cards, c)
	}
	return cards, rows.Err()
}

// PolicyVersion is version id (policy.VersionByID), the one a task
// pinned.
func (s *projectsStore) PolicyVersion(ctx context.Context, id int64) (policy.Version, bool, error) {
	return policy.VersionByID(ctx, s.db, id)
}

// CurrentPolicy is the version in force (policy.Current), false when
// none was ever loaded.
func (s *projectsStore) CurrentPolicy(ctx context.Context) (policy.Version, bool, error) {
	return policy.Current(ctx, s.db)
}

// SweepHolds books the holds whose caller never released them, at their
// full amount (policy.SweepHolds).
func (s *projectsStore) SweepHolds(ctx context.Context) (int, error) {
	return policy.SweepHolds(ctx, s.db)
}

// Costs is the ledger's days from from to to, both included
// (policy.LedgerCosts).
func (s *projectsStore) Costs(ctx context.Context, from, to time.Time) (policy.Costs, error) {
	return policy.LedgerCosts(ctx, s.db, from, to)
}

// Enforced is the spend the caps count at at, the board's figures
// against the day, month and premium caps (policy.LedgerEnforced).
func (s *projectsStore) Enforced(ctx context.Context, at time.Time) (policy.Enforced, error) {
	return policy.LedgerEnforced(ctx, s.db, at)
}

// ResetCap restarts cap's count for login (policy.ResetCap): the day's
// and the month's with repository "", a project's with its repository,
// when seen is the newest reset of the cap in its period, 0 for none.
func (s *projectsStore) ResetCap(ctx context.Context, cap, repository, login string, seen int64) (policy.CapReset, error) {
	return policy.ResetCap(ctx, s.db, cap, repository, login, seen)
}

// CapResets are the resets with at in [from, to), newest first
// (policy.CapResets).
func (s *projectsStore) CapResets(ctx context.Context, from, to time.Time) ([]policy.CapReset, error) {
	return policy.CapResets(ctx, s.db, from, to)
}

// NewestCapReset is the newest reset of cap, of repository for a
// project's ("" for the day's and the month's), in the cap's UTC period of
// at (policy.NewestCapReset); nil without one.
func (s *projectsStore) NewestCapReset(ctx context.Context, cap, repository string, at time.Time) (*policy.CapReset, error) {
	return policy.NewestCapReset(ctx, s.db, cap, repository, at)
}

// ModelCalls are task taskID's model calls, oldest first
// (policy.ModelCalls).
func (s *projectsStore) ModelCalls(ctx context.Context, taskID string) ([]policy.ModelCall, error) {
	return policy.ModelCalls(ctx, s.db, taskID)
}

// Free is the headroom the gateway fits a task's next call into
// (policy.ReadFree): the task's own and its outstanding holds, and the
// free task, day, month and project headroom under r's caps.
func (s *projectsStore) Free(ctx context.Context, r policy.HoldRequest) (policy.TaskFree, policy.Free, error) {
	return policy.ReadFree(ctx, s.db, r)
}

// CalibrateEstimate is model call r calibrated for an estimate of calls
// not yet made, and the ref's mean output (policy.CalibrateEstimate).
func (s *projectsStore) CalibrateEstimate(ctx context.Context, r policy.HoldRequest) (policy.HoldRequest, int, error) {
	return policy.CalibrateEstimate(ctx, s.db, r)
}

// Opening is how the task's own newest sessions opened on ref
// (policy.ReadOpening).
func (s *projectsStore) Opening(ctx context.Context, taskID, ref string) (policy.Opening, error) {
	return policy.ReadOpening(ctx, s.db, taskID, ref)
}

// CallTotals sums the tasks' audit call rows — their tokens and modeled
// pay-as-you-go cost to date, and the credits the GLM Coding Plan derives
// from the tokens of each deployment that answered — in one query, with
// no stored aggregate. Credits are computed here, at read
// time, never stored (roadmap 206); a deployment the plan holds no rate
// for contributes its tokens and cost but no credits. A task without
// call rows is absent from the answer.
func (s *projectsStore) CallTotals(ctx context.Context, tasks []string) (map[string]policy.CallTotals, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT task_id, deployment, sum(prompt_tokens), sum(cached_tokens), sum(output_tokens), COALESCE(sum(call_cost_eur), 0)::float8
		 FROM audit WHERE task_id = ANY($1) GROUP BY task_id, deployment`, tasks)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	totals := map[string]policy.CallTotals{}
	for rows.Next() {
		var id, deployment string
		var t policy.CallTotals
		if err := rows.Scan(&id, &deployment, &t.Prompt, &t.Cached, &t.Output, &t.ModeledEUR); err != nil {
			return nil, err
		}
		if rate, ok := policy.CreditRateOf(deployment); ok {
			t.Credits = rate.Credits(t.Prompt, t.Cached, t.Output)
		}
		sum := totals[id]
		sum.Prompt, sum.Cached, sum.Output = sum.Prompt+t.Prompt, sum.Cached+t.Cached, sum.Output+t.Output
		sum.ModeledEUR, sum.Credits = sum.ModeledEUR+t.ModeledEUR, sum.Credits+t.Credits
		totals[id] = sum
	}
	return totals, rows.Err()
}

var _ PolicyStore = (*PGStore)(nil)

// Aliases are the ladder's models as the gateway sees them: without the
// opencode provider prefix ("factory/small" is "small").
func (l ModelLadder) Aliases() []string {
	return []string{aliasOf(l.Start), aliasOf(l.Stronger)}
}

// sessionModel is the model a plan or report session of t runs on under
// d: the session_model of t's class under model's opencode
// provider, else model.
func sessionModel(d policy.Document, t kernel.Task, model string) string {
	m := d.SessionModel(t.RequiredCapabilities)
	if m == "" {
		return model
	}
	return onAlias(model, m)
}

// onAlias is alias under model's opencode provider, alias alone for a
// model without one.
func onAlias(model, alias string) string {
	if provider, _, ok := strings.Cut(model, "/"); ok {
		return provider + "/" + alias
	}
	return alias
}

// aliasOf is model without its opencode provider prefix.
func aliasOf(model string) string {
	if _, alias, ok := strings.Cut(model, "/"); ok {
		return alias
	}
	return model
}

// SourceConfig is the source of a task filed for a refused configuration
// commit.
const SourceConfig = "config"

// ConfigBook is what the configuration alarm keeps: the human task and
// one alerts row per refused commit.
type ConfigBook interface {
	// CreateTask stores t, the human-lane task of a refused commit.
	CreateTask(ctx context.Context, t kernel.Task) error
	// ListTasksByStatus lists the tasks of one status, the open
	// rejections among waiting-human.
	ListTasksByStatus(ctx context.Context, status string) ([]kernel.Task, error)
	// TransitionTask moves task id to status to, from one of from.
	TransitionTask(ctx context.Context, id string, from []string, to string) error
	// InsertAlert stores a, answered with its id.
	InsertAlert(ctx context.Context, a Alert) (int64, error)
	// AlertByFingerprint is the alert of kind and fingerprint, false when
	// none was raised yet.
	AlertByFingerprint(ctx context.Context, kind, fingerprint string) (Alert, bool, error)
	// SetAlertTask links alert id to task taskID, detail added to its
	// detail.
	SetAlertTask(ctx context.Context, id int64, taskID string, detail map[string]any) error
	// ResolveAlert judges alert id of kind with verdict by, detail added
	// to its detail.
	ResolveAlert(ctx context.Context, id int64, kind, verdict, by string, detail map[string]any) error
	// InsertIntakeEvent records e, answered with its id.
	InsertIntakeEvent(ctx context.Context, e IntakeEvent) (int64, error)
	CreateHumanCard(ctx context.Context, t kernel.Task, ask HumanAsk) (kernel.Task, bool, error)
	TaskByIssue(ctx context.Context, repository string, issueNumber int64) (kernel.Task, bool, error)
	// IntakeEvents are task taskID's intake events, oldest first.
	IntakeEvents(ctx context.Context, taskID string) ([]IntakeEvent, error)
	// ConfirmFactoryClose confirms task taskID's factory-close intake
	// event of comment issue.
	ConfirmFactoryClose(ctx context.Context, taskID string, issue int64) error
	projectLookup
	taskReader
}

// ConfigAlarm raises a refused commit of the configuration tree:
// a human-lane issue on the tree's repository and an alerts row of
// kind config_rejected, once per commit.
type ConfigAlarm struct {
	// Store keeps the alarm's tasks and alerts.
	Store ConfigBook
	// Forgejo files the issues a refused commit raises.
	Forgejo *forge.Forgejo
	// Repo holds the tree in directory Dir.
	Repo kernel.Repo
	// Dir is the tree's directory in Repo, what the issues link to.
	Dir string
	// Metrics counts the outcome of the tasks Resolve ends; nil counts none.
	Metrics *telemetry.Metrics
	// Timeline records the card's card_created and its ask; nil records none.
	Timeline *Timeline
}

// ConfigStays is what a rejected configuration leaves in force: current,
// when one is loaded.
func ConfigStays(current policy.Version, loaded bool) string {
	if !loaded {
		return "No version is current: factoryd cannot run tasks until a valid commit lands."
	}
	return fmt.Sprintf("Version %d (commit %s) stays current.", current.ID, current.Commit)
}

// Raise is PolicyLoader.Rejected. The alerts row, the dedupe key, is
// written first and linked to the task once the issue is filed, so a
// failed filing is tried again without a second issue.
func (a *ConfigAlarm) Raise(ctx context.Context, commit string, reason error, current policy.Version, loaded bool) error {
	row, ok, err := a.Store.AlertByFingerprint(ctx, AlertConfigRejected, commit)
	if err != nil || row.TaskID != "" {
		return err
	}
	if !ok {
		if row.ID, err = a.Store.InsertAlert(ctx, Alert{Kind: AlertConfigRejected, Source: "loader", Fingerprint: commit,
			Detail: map[string]any{"commit": commit, "repository": a.Repo.String(), "reason": reason.Error(), "current": current.ID}}); err != nil {
			return err
		}
	}
	short := commit[:min(10, len(commit))]
	stays := ConfigStays(current, loaded)
	link := fmt.Sprintf("%s/%s/src/commit/%s/%s", a.Forgejo.PublicURL, a.Repo, commit, a.Dir)
	t, err := EscalateToHuman(ctx, a.Store, a.Forgejo, a.Repo, ConfigRejectedQuestion(a.Dir, short, link, stays, reason.Error()), "factoryd", kernel.Task{
		SHA: commit, Source: SourceConfig,
	})
	if err != nil {
		return err
	}
	return a.Store.SetAlertTask(ctx, row.ID, t.ID, map[string]any{"issue": t.IssueNumber})
}

// ReadFailing is PolicyLoader.ReadFailing: an alerts row, judged real,
// without an issue, since what fails may be the way to Forgejo.
func (a *ConfigAlarm) ReadFailing(ctx context.Context, err error) error {
	_, ierr := a.Store.InsertAlert(ctx, Alert{Kind: AlertConfigRejected, Source: "read", Verdict: VerdictReal, ResolvedBy: "factoryd",
		Detail: map[string]any{"repository": a.Repo.String(), "error": err.Error(), "failed_reads": readFailureStreak}})
	return ierr
}

// Resolve is PolicyLoader.Loaded: a valid commit loaded. Every open
// rejection is fixed: each issue gets a comment naming the commit and is
// closed as the bot, its task ends done, and its alert is judged real.
func (a *ConfigAlarm) Resolve(ctx context.Context, v policy.Version) error {
	var open []kernel.Task
	for _, status := range humanCardWaits {
		waiting, err := a.Store.ListTasksByStatus(ctx, status)
		if err != nil {
			return err
		}
		open = append(open, waiting...)
	}
	for _, t := range open {
		if t.Source != SourceConfig || t.Repository != a.Repo.String() {
			continue
		}
		row, ok, err := a.Store.AlertByFingerprint(ctx, AlertConfigRejected, t.SHA)
		if err != nil {
			return err
		}
		if ok && row.Verdict == "" {
			if err := a.Store.ResolveAlert(ctx, row.ID, AlertConfigRejected, VerdictReal, "factoryd", map[string]any{"fixed_by": v.Commit}); err != nil {
				return err
			}
		}
		msg := fmt.Sprintf("The factory loaded commit %s as version %d, so this rejection is resolved.", textutil.ShortSHA(v.Commit), v.ID)
		if err := a.Timeline.WithdrawAsk(ctx, t, msg, nil); err != nil {
			return err
		}
		if err := closeIssueAsFactory(ctx, a.Store, a.Forgejo, t, msg); err != nil {
			return err
		}
		if err := a.Store.TransitionTask(ctx, t.ID, humanCardWaits, "done"); err != nil {
			return err
		}
		countOutcome(ctx, a.Metrics, a.Store, t, "done")
		log.Printf("config: commit %s ended card %s of rejected commit %s, done", v.Commit, cardName(t), t.SHA)
	}
	return nil
}

// projectsRoutes are the intake API's reads of the policy and the costs.
func projectsRoutes(store PolicyStore) []Route {
	return []Route{
		{"GET /policy", BearerIntake, PolicyHandler(store)},
		{"GET /costs", BearerIntake, CostsHandler(store)},
	}
}
