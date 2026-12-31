//go:build unix

package main

// The worker's half of the interim push: POST /wip on the message server
// answers factoryd with one WIP commit of the worker's own on the
// session's start commit and its objects as a git bundle. It runs in the
// worker process, kills nothing, asks for no token and pushes nothing —
// the push rules and the push itself are factoryd's, with its own
// credential, save the sync with main the staged tree takes (SyncOnMain),
// whose refusal answers 409. The commit is built the checkpointer's way: a
// fresh repo of the worker's own borrowing the agent repo's objects,
// safeGit on every git, brief.json excluded, scratch reproduction tests
// dropped — a snapshot of a moving tree is valid, as the checkpoint's
// comment says.

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// wipBundleCap bounds the bundle one answer streams: factoryd's own bound
// on the bundle it indexes (wipBundleCap in internal/factoryd).
const wipBundleCap = 16 << 20

// wipCommitHeader names the answer's commit to factoryd; the body is the
// bundle of base..commit.
const wipCommitHeader = "Wip-Commit"

// wipServe answers POST /wip for one session: the agent's clone, the
// session's start commit and main.
type wipServe struct {
	e       workerEnv
	repoDir string // the agent's clone
	// base is the session's start commit, mainHead the main it starts
	// from
	base, mainHead string
	log            func(string, ...any)
	mu             sync.Mutex // one /wip at a time
	// ended: the agent's run is over. An ask an agent's commit started is
	// refused from then on: the end push takes the work, and factoryd drops
	// such an ask's work.
	ended atomic.Bool
	// probe is a test's look at the staging repo before it is removed,
	// probeEnv at the environment of each git the /wip path spawns.
	probe, probeEnv func(dirOrEnv string)
}

// end marks the agent's run over: an ask an agent's commit starts after it
// is refused.
func (w *wipServe) end() { w.ended.Store(true) }

func newWipServe(e workerEnv, repoDir, base, mainHead string, log func(string, ...any)) *wipServe {
	return &wipServe{e: e, repoDir: repoDir, base: base, mainHead: mainHead, log: log}
}

// serve mounts POST /wip under the session's bearer.
func (w *wipServe) serve(mux *http.ServeMux, authorized func(http.ResponseWriter, *http.Request) bool) {
	mux.HandleFunc("POST /wip", func(rw http.ResponseWriter, r *http.Request) {
		if !authorized(rw, r) {
			return
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		onCommit := r.URL.RawQuery == worker.WipOnCommit
		if onCommit && w.ended.Load() {
			http.Error(rw, "the agent's run is over: the end push carries its work", http.StatusServiceUnavailable)
			return
		}
		commit, bundle, done, err := w.stage(onCommit)
		if done != nil {
			// the staging repo outlives the body it answers, and a failed
			// stage leaves one behind too: done is the only remover of the
			// .wip- dir, so it runs on every path that has one
			defer done()
		}
		if err != nil {
			code := http.StatusInternalServerError
			switch {
			case errors.Is(err, worker.ErrPushRefused):
				// a refusal of the work itself, which factoryd hands the agent
				code = http.StatusConflict
			case errors.Is(err, errHeldBack):
				code = http.StatusServiceUnavailable
			}
			http.Error(rw, err.Error(), code)
			return
		}
		if commit == "" {
			// the tree is the start's: there is nothing to ship
			rw.WriteHeader(http.StatusNoContent)
			return
		}
		defer bundle.Close() // #nosec G307 -- the body is done with; a read file's close failure is not worth an answer
		fi, err := bundle.Stat()
		if err != nil || fi.Size() > wipBundleCap {
			http.Error(rw, "the work tree's bundle is over the answer's bound", http.StatusInternalServerError)
			return
		}
		rw.Header().Set(wipCommitHeader, commit)
		rw.Header().Set("Content-Type", "application/x-git-bundle")
		rw.Header().Set("Content-Length", strconv.FormatInt(fi.Size(), 10))
		_, _ = io.Copy(rw, bundle)
	})
}

// errHeldBack refuses an ask an agent's commit started while the agent's
// HEAD is no commit to keep (keptHead).
var errHeldBack = errors.New("the agent's HEAD is no commit past the start on its branch, or a git operation is under way: the work is held back")

// stage builds snapshot's answer with the staging repo held open: the
// bundle it returns sits inside that repo, so done — which gives a test
// its look and then removes the repo — must not run before the answer's
// body is written. commit is empty, with no bundle, when the tree is the
// start's. onCommit holds back a HEAD that is no commit to keep.
func (w *wipServe) stage(onCommit bool) (commit string, bundle *os.File, done func(), err error) {
	own, err := os.MkdirTemp(filepath.Dir(w.repoDir), ".wip-")
	if err != nil {
		return "", nil, nil, err
	}
	done = func() {
		if w.probe != nil {
			w.probe(own)
		}
		os.RemoveAll(own) // #nosec G104 -- the staging repo is done with; a removal that fails leaves a temp dir
	}
	if commit, err = w.commit(own, onCommit); err != nil || commit == "" {
		return "", nil, done, err
	}
	git := w.git(own)
	// the staged tree is not reachable from the agent's HEAD, so the
	// bundle's tip is the WIP commit itself: the objects the answer ships
	// are the base's lack, not the agent's history
	if _, err := git(nil, "update-ref", "refs/heads/wip", commit); err != nil {
		return "", nil, done, err
	}
	path := filepath.Join(own, "wip.bundle")
	if _, err := git(nil, "bundle", "create", "-q", path, w.base+"..refs/heads/wip"); err != nil {
		return "", nil, done, err
	}
	if bundle, err = os.Open(path); err != nil { // #nosec G304 -- a path this file built itself, inside the staging repo it made
		return "", nil, done, err
	}
	return commit, bundle, done, nil
}

// handIn is the refusal of the agent's hand-in, "" when there is none or
// the work could not be staged: the sync with main refuses the work, or
// the work, committed as an interim push commits it, does not merge into
// main at the session's start, which the merge queue would send back, or
// the pull request's diff weakens the tests (lostTests). A session
// that changed nothing answers for the tests alone.
func (w *wipServe) handIn(ctx context.Context) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	own, err := os.MkdirTemp(filepath.Dir(w.repoDir), ".wip-")
	if err != nil {
		w.log("hand-in: %v", err)
		return ""
	}
	defer os.RemoveAll(own) // #nosec G104 -- the staging repo is done with; a removal that fails leaves a temp dir
	commit, err := w.commit(own, false)
	switch {
	case errors.Is(err, worker.ErrPushRefused):
		return "The end push will refuse your work: " + err.Error()
	case err != nil:
		w.log("hand-in: %v", err)
		return ""
	}
	idle := commit == ""
	if idle {
		commit = w.base
	}
	out, _, err := w.e.runGitCapped(ctx, own, nil, maxGitOutput, "merge-tree", "--write-tree", "--name-only", "--no-messages", "refs/heads/main", commit)
	exit := (*exec.ExitError)(nil)
	switch {
	case err == nil:
		return w.lostTests(ctx, own, commit, idle)
	case !errors.As(err, &exit) || exit.ExitCode() != 1:
		w.log("hand-in: %v", err)
		return ""
	case idle:
		return ""
	}
	_, files, _ := strings.Cut(strings.TrimSpace(out), "\n")
	into := w.e.mergesInto()
	return "Your work does not merge into " + into + ": it conflicts with " + into + " in " + strings.Join(strings.Split(files, "\n"), ", ") +
		", and the merge queue would send it back. " + worker.MergeAction(into)
}

// lostTests is the refusal of a change that skips, removes or excludes a Go
// test (worker.Cheats). It reads the diff that the pull request shows the policy
// gate: from the commit where the branch left main to commit, in the shape that
// the end push gives it (worker.SyncMerge), or as the branch holds it when the
// session is idle. No index is there for git to read attributes from, as in
// Forgejo's bare repository.
func (w *wipServe) lostTests(ctx context.Context, own, commit string, idle bool) string {
	if !idle {
		g := pushRulesGit{ctx, w.e}
		tree, err := g.Git(own, "rev-parse", commit+"^{tree}")
		if err == nil {
			commit, _, err = worker.SyncMerge(g, own, commit, tree, w.base, "", w.mainHead, botIdentity, "the work")
		}
		if err != nil {
			w.log("hand-in: the tests: %v", err)
			return ""
		}
	}
	diff, cut, err := w.e.runGitCapped(ctx, own, []string{"GIT_INDEX_FILE=" + filepath.Join(own, "no-index")}, forge.MaxDiffRead,
		"diff", "--find-renames", "--no-ext-diff", "--no-textconv", "--no-color", "refs/heads/main..."+commit)
	if err != nil || cut {
		w.log("hand-in: the tests: diff past %d bytes: %t: %v", forge.MaxDiffRead, cut, err)
		return ""
	}
	found := worker.Cheats(forge.SplitDiff(diff))
	if len(found) == 0 {
		return ""
	}
	return "Your change skips a Go test, removes one or takes one out of the build. The factory sends such a change back to a session. " +
		"Do what each line says, then end the session again.\n\n- " + strings.Join(found, "\n- ")
}

// git runs the worker's git in the staging repo own.
func (w *wipServe) git(own string) func(env []string, args ...string) (string, error) {
	return func(env []string, args ...string) (string, error) {
		if w.probeEnv != nil {
			w.probeEnv(strings.Join(append(gitEnv(w.e.gitTrace), env...), "\n"))
		}
		return w.e.runGit(own, env, args...)
	}
}

// commit stages the agent's work as one WIP commit of the worker's own in
// the empty staging directory own, whose repo also holds main at the
// session's start as refs/heads/main. commit is empty when the tree is the
// start's. onCommit holds back a HEAD that is no commit to keep.
func (w *wipServe) commit(own string, onCommit bool) (string, error) {
	git := w.git(own)
	if _, err := git(nil, "init", "-q"); err != nil {
		return "", err
	}
	// the adapter writes brief.json into the work tree; it must never be committed
	if err := os.WriteFile(filepath.Join(own, ".git", "info", "exclude"), []byte("/brief.json\n"), 0o600); err != nil {
		return "", err
	}
	if _, err := git(nil, "fetch", "-q", "--no-tags", uploadPack, w.repoDir,
		"+HEAD:refs/heads/agent", "+"+w.base+":refs/heads/start", "+"+w.mainHead+":refs/heads/main"); err != nil {
		return "", err
	}
	agent, err := git(nil, "rev-parse", "refs/heads/agent")
	if err != nil {
		return "", err
	}
	// a held-back ask pays for no staging
	if onCommit && !keptHead(func(args ...string) (string, error) { return git(nil, args...) }, w.repoDir, w.e.branch, w.base, agent) {
		return "", errHeldBack
	}
	env := []string{"GIT_DIR=" + filepath.Join(own, ".git"), "GIT_WORK_TREE=" + w.repoDir}
	for _, args := range [][]string{{"read-tree", "refs/heads/agent"}, {"add", "-A"}} {
		if _, err := git(env, args...); err != nil {
			return "", err
		}
	}
	if err := dropScratchReproTests(own, env, w.e); err != nil {
		return "", err
	}
	tree, err := git(env, "write-tree")
	if err != nil {
		return "", err
	}
	bases := worker.ReadMainBases(pushRulesGit{context.Background(), w.e}, own, w.base, w.mainHead, agent)
	bases.Into = w.e.into
	if tree, err = worker.SyncOnMain(pushRulesGit{context.Background(), w.e}, own, bases, w.base, agent, tree); err != nil {
		return "", err
	}
	startTree, err := git(nil, "rev-parse", w.base+"^{tree}")
	if err != nil {
		return "", err
	}
	if tree == startTree {
		return "", nil
	}
	parents, _ := sessionParents(w.e, own, w.base, bases)
	message, err := commitMessage(w.e, own, w.base, agent, w.mainHead, revertUnderWay(w.repoDir))
	if err != nil {
		return "", err
	}
	return git(botIdentity, append(append([]string{"commit-tree", tree}, parents...), "-m", message)...)
}
