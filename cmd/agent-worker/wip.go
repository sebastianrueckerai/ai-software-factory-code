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
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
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
	// started counts the /wip asks begun; served is the number, in that
	// count, of the last ask whose answer shipped
	started, served atomic.Int64
	// ended: the agent's run is over. An ask an agent's commit started is
	// refused from then on: the end push takes the work, and factoryd drops
	// such an ask's work, so its answer must not end holdForAsk's wait.
	ended atomic.Bool
	// probe is a test's look at the staging repo before it is removed,
	// probeEnv at the environment of each git the /wip path spawns.
	probe, probeEnv func(dirOrEnv string)
}

// end marks the agent's run over and answers the asks begun so far, the
// baseline of holdForAsk: an ask an agent's commit starts after it is held
// back, so only factoryd's own ask can end the hold.
func (w *wipServe) end() int64 {
	w.ended.Store(true)
	return w.started.Load()
}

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
		n := w.started.Add(1)
		served := false // only an answer that shipped its work ends a hold
		defer func() {
			if served {
				w.served.Store(n)
			}
		}()
		onCommit := r.URL.RawQuery == factoryd.WipOnCommit
		if onCommit && w.ended.Load() {
			http.Error(rw, "the agent's run is over: the end push takes its work", http.StatusServiceUnavailable)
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
			case errors.Is(err, factoryd.ErrPushRefused):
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
			served = true
			return
		}
		fi, err := os.Stat(bundle)
		if err != nil || fi.Size() > wipBundleCap {
			http.Error(rw, "the work tree's bundle is over the answer's bound", http.StatusInternalServerError)
			return
		}
		f, err := os.Open(bundle) // #nosec G304 -- a path this file built itself, inside the staging repo it made
		if err != nil {
			http.Error(rw, err.Error(), http.StatusInternalServerError)
			return
		}
		defer f.Close() // #nosec G307 -- the body is done with; a read file's close failure is not worth an answer
		rw.Header().Set(wipCommitHeader, commit)
		rw.Header().Set("Content-Type", "application/x-git-bundle")
		rw.Header().Set("Content-Length", strconv.FormatInt(fi.Size(), 10))
		if _, err := io.Copy(rw, f); err == nil {
			served = true
		}
	})
}

// overBoundHold is the longest a session whose end push the line bound
// refused holds its endpoint for factoryd's ask of the finished work; after
// a stop it is the grace the pod has left, less overBoundMargin for the
// result line.
const (
	overBoundHold   = 40 * time.Second
	overBoundMargin = 5 * time.Second
	// stopGrace is the pod's termination grace (workerTerminationGrace in
	// internal/factoryd)
	stopGrace = 60 * time.Second
)

// holdFor is how long a session holds for the ask: overBoundHold, or after
// a SIGTERM that came at stopped, the grace left less the margin, which the
// end push's own time has already eaten from.
func holdFor(stopped, now time.Time) time.Duration {
	if stopped.IsZero() {
		return overBoundHold
	}
	return max(0, min(overBoundHold, stopGrace-now.Sub(stopped)-overBoundMargin))
}

// holdForAsk waits until an ask that began after the since-th is served,
// or until d: the result line, which ends the pod, waits behind it. A
// check-in's ask under way at since may have staged the tree before the
// agent's last write, so it does not end the wait, and an ask that failed
// does not either: factoryd asks again inside the hold.
func (w *wipServe) holdForAsk(since int64, d time.Duration) bool {
	timeout := time.NewTimer(d)
	defer timeout.Stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for w.served.Load() <= since {
		select {
		case <-timeout.C:
			return false
		case <-tick.C:
		}
	}
	return true
}

// errHeldBack refuses an ask an agent's commit started while the agent's
// HEAD is no commit to keep (keptHead).
var errHeldBack = errors.New("the agent's HEAD is no commit past the start on its branch, or a git operation is under way: the work is held back")

// stage builds snapshot's answer with the staging repo held open: the
// bundle it returns sits inside that repo, so done — which gives a test
// its look and then removes the repo — must not run before the answer's
// body is written. commit is empty, with no bundle, when the tree is the
// start's. onCommit holds back a HEAD that is no commit to keep.
func (w *wipServe) stage(onCommit bool) (commit, bundle string, done func(), err error) {
	own, err := os.MkdirTemp(filepath.Dir(w.repoDir), ".wip-")
	if err != nil {
		return "", "", nil, err
	}
	done = func() {
		if w.probe != nil {
			w.probe(own)
		}
		os.RemoveAll(own) // #nosec G104 -- the staging repo is done with; a removal that fails leaves a temp dir
	}
	git := func(env []string, args ...string) (string, error) {
		if w.probeEnv != nil {
			w.probeEnv(strings.Join(append(gitEnv(w.e.gitTrace), env...), "\n"))
		}
		return w.e.runGit(own, env, args...)
	}
	if _, err := git(nil, "init", "-q"); err != nil {
		return "", "", done, err
	}
	// the adapter writes brief.json into the work tree; it must never be committed
	if err := os.WriteFile(filepath.Join(own, ".git", "info", "exclude"), []byte("/brief.json\n"), 0o600); err != nil {
		return "", "", done, err
	}
	if _, err := git(nil, "fetch", "-q", "--no-tags", uploadPack, w.repoDir,
		"+HEAD:refs/heads/agent", "+"+w.base+":refs/heads/start", "+"+w.mainHead+":refs/heads/main"); err != nil {
		return "", "", done, err
	}
	agent, err := git(nil, "rev-parse", "refs/heads/agent")
	if err != nil {
		return "", "", done, err
	}
	// a held-back ask pays for no staging
	if onCommit && !keptHead(func(args ...string) (string, error) { return git(nil, args...) }, w.repoDir, w.e.branch, w.base, agent) {
		return "", "", done, errHeldBack
	}
	env := []string{"GIT_DIR=" + filepath.Join(own, ".git"), "GIT_WORK_TREE=" + w.repoDir}
	for _, args := range [][]string{{"read-tree", "refs/heads/agent"}, {"add", "-A"}} {
		if _, err := git(env, args...); err != nil {
			return "", "", done, err
		}
	}
	if err := dropScratchReproTests(own, env, w.e); err != nil {
		return "", "", done, err
	}
	tree, err := git(env, "write-tree")
	if err != nil {
		return "", "", done, err
	}
	bases := factoryd.ReadMainBases(pushRulesGit{context.Background(), w.e}, own, w.base, w.mainHead, agent)
	if tree, err = factoryd.SyncOnMain(pushRulesGit{context.Background(), w.e}, own, bases, w.base, agent, tree); err != nil {
		return "", "", done, err
	}
	startTree, err := git(nil, "rev-parse", w.base+"^{tree}")
	if err != nil {
		return "", "", done, err
	}
	if tree == startTree {
		return "", "", done, nil
	}
	parents, _ := sessionParents(w.e, own, w.base, bases)
	if commit, err = git(botIdentity, append(append([]string{"commit-tree", tree}, parents...), "-m", commitMessage(w.e))...); err != nil {
		return "", "", done, err
	}
	// the staged tree is not reachable from the agent's HEAD, so the
	// bundle's tip is the WIP commit itself: the objects the answer ships
	// are the base's lack, not the agent's history
	if _, err := git(nil, "update-ref", "refs/heads/wip", commit); err != nil {
		return "", "", done, err
	}
	bundle = filepath.Join(own, "wip.bundle")
	if _, err := git(nil, "bundle", "create", "-q", bundle, w.base+"..refs/heads/wip"); err != nil {
		return "", "", done, err
	}
	return commit, bundle, done, nil
}
