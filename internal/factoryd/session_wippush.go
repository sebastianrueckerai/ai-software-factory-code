package factoryd

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"

	"net"
	"regexp"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// The interim push of a session's work in progress, factoryd's half of
// the check-in's shipping: the worker's half (its /wip, which stages one
// WIP commit of its own on the session's start and ships it as a bundle)
// answers, and this half asks, guards and pushes.

// wipOutcome is one interim push's result: the head it landed on the task
// branch, and the sentence of a push rule's refusal when one refused the
// work — a refusal the agent can act on, so it reaches the session and
// the check-in's ask (session_run.go). A failure that is no refusal — a pod
// that hangs, a body that is no bundle, a WIP from another history — is
// factoryd's or the sandbox's own, and lands nowhere the agent sees.
type wipOutcome struct {
	head    string
	refusal string
	parts   wipParts
	// unpushed says why work the pod held did not reach the branch, when
	// it did not: the ask failed, the slot was not free in time, the push
	// failed or was refused
	unpushed string
	// askFailed: the pod's answer failed, which asking again may mend
	askFailed bool
}

// wipPart is one file of the pushed work and the lines it changes
// (added plus deleted), the parts a replan cuts the card's work along.
type wipPart struct {
	Path  string `json:"path"`
	Lines int    `json:"lines"`
}

// wipParts are the files of the card's work on the pushed branch against
// main: the largest wipPartsMax of them and the count of the rest, none
// when the listing failed, which costs the push nothing: it is
// information.
type wipParts struct {
	list []wipPart
	more int
}

// interimSlot is the one slot of the interim push's body handling, and
// wipSlotWait the longest a check-in waits for it. A var, so a test
// shortens it.
var (
	interimSlot = make(chan struct{}, 1)
	wipSlotWait = 2 * time.Minute
)

// commitPushGap is the least time between two interim pushes the agent's
// commits start (runSession): each holds interimSlot, which every session's
// check-in and stop queue for, through a fetch and a push, and asks the pod
// to stage up to wipBundleCap. A var, so a test shortens it.
var commitPushGap = time.Minute

// commitPushTries bounds the asks of one HEAD whose ask failed, not its
// work: each comes commitPushGap after the last.
const commitPushTries = 3

// commitLandBound bounds the landing of an interim push an agent's commit
// started, which holds interimSlot: far under wipSlotWait, so a stop's take
// of another session never runs out of its wait behind an optional push.
// commitYieldWait bounds how long a check-in or a stop's take waits for such a push's ask, which the pod answers one at
// a time, before it asks the pod itself. Vars, so a test shortens them.
var (
	commitLandBound = 30 * time.Second
	commitYieldWait = 10 * time.Second
)

// errWipLease is a push whose lease the task branch no longer matches:
// another push moved it.
var errWipLease = errors.New("the task branch moved")

// wipTip is the head the session's interim pushes last landed on the task
// branch, which the next one's lease expects as the branch's tip.
type wipTip struct {
	mu   sync.Mutex
	head string
}

func (w *wipTip) get() string {
	if w == nil {
		return ""
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.head
}

func (w *wipTip) set(head string) {
	if w != nil {
		w.mu.Lock()
		w.head = head
		w.mu.Unlock()
	}
}

// interimPush is the check-in's interim push of the session's work in
// progress: it asks the running pod's /wip for the work the agent holds,
// and pushes what the push rules (session_pushrules.go) let it push to the task
// branch under factoryd's own credential, the bot's login, never a
// token the session holds. A session that dies anyway loses only the
// minutes since the last check-in, so nothing here stops or answers
// anything: every failure is logged and recorded, and the check-in runs
// on — the work stays in the sandbox and the next check-in retries. A
// report session ships no card's code and pushes nothing, and a session
// whose start never resolved pushes nothing either. A push that lands
// records the wip_pushed timeline step with the commit it landed.
func (r *session) interimPush(ctx context.Context, t kernel.Task, s sessionSpec, ns, pod string, workerStop <-chan struct{}) wipOutcome {
	commit, bundle, out := r.askWip(ctx, t, s, ns, pod, workerStop, false)
	if bundle == "" {
		return out
	}
	return r.shipWip(ctx, t, s, commit, bundle)
}

// stopTakenNote leads the finding that says where the work a stop took
// sits: an interim commit, no finished work — no gate judges it, no pull
// request opens on it.
const stopTakenNote = "the session's work, taken at the stop, is an interim commit on"

// stopUnpushed leads the finding that says why the stop's taking pushed
// nothing: a stop's work is never lost silently.
const stopUnpushed = "the session's work at the stop was not pushed: "

// wipAskMargin is what a stopped pod's grace keeps back for the result
// line: the worker's work in progress is asked for until the grace less
// this.
const wipAskMargin = 5 * time.Second

// takeStopWork is a stop's taking of the session's work: the worker's
// own end push did not land within its grace — no result came, the stop
// is the session's last word — so the stop asks the pod for the work it
// holds and ships it through the interim push's machinery, within what
// is left of the pod's grace.
// Only a missed end push takes here, never before it: a worker that
// pushes on time pays no duplicate push and no race. A session that
// holds no bundle to take (an empty startRef, nothing asked) returns at
// once: it asks nothing and waits no ask-bound. Where the head lands the
// outcome carries it; where no push can land the outcome says the
// unpushed work in the open, never a silent bare no-result.
func (r *session) takeStopWork(ctx context.Context, t kernel.Task, s sessionSpec, ns, pod string, workerStop <-chan struct{}, stoppedAt time.Time) wipOutcome {
	if s.report || !wipCommitID.MatchString(s.startRef) {
		return wipOutcome{}
	}
	if stoppedAt.IsZero() {
		stoppedAt = time.Now()
	}
	// after the stop the worker has what is left of its grace, less a
	// margin for the end it never made, to hand the work over
	askCtx, cancel := context.WithDeadline(ctx, stoppedAt.Add(workerTerminationGrace-wipAskMargin))
	defer cancel()
	var commit, bundle string
	var landed wipOutcome
	// a failed ask of the worker, which holds its endpoint for it, is
	// asked again inside the hold
	for try := 0; try < 3; try++ {
		if commit, bundle, landed = r.askWip(askCtx, t, s, ns, pod, workerStop, false); !landed.askFailed || try == 2 {
			break
		}
		select {
		case <-askCtx.Done():
		case <-time.After(2 * time.Second):
		}
		if askCtx.Err() != nil {
			break
		}
	}
	if landed.askFailed && errors.Is(askCtx.Err(), context.DeadlineExceeded) {
		landed.unpushed = "the time left for the push ran out before the pod handed the work over"
	}
	if bundle == "" {
		return landed
	}
	// the bundle is in hand: the pod's grace no longer bounds the push
	return r.shipWip(context.WithoutCancel(ctx), t, s, commit, bundle)
}

// askWip is the interim push's ask of the pod: the WIP commit and the
// bundle the pod shipped, or no bundle and the outcome that says why.
// onCommit marks the ask an agent's commit started, which the pod asks
// once and holds back when the work is no commit to keep (503).
func (r *session) askWip(ctx context.Context, t kernel.Task, s sessionSpec, ns, pod string, workerStop <-chan struct{}, onCommit bool) (string, string, wipOutcome) {
	if s.report || !wipCommitID.MatchString(s.startRef) {
		return "", "", wipOutcome{}
	}
	path, wait := "/wip", checkinBriefWait
	if onCommit {
		path, wait = "/wip?"+worker.WipOnCommit, 0
	}
	commit, bundle, err := r.postWorkerWip(ctx, workerStop, ns, pod, s.messageToken, path, wait)
	var answer *workerAnswer
	switch {
	case errors.Is(err, errWorkerStop):
		// factoryd stopping cuts the ask: its own shutdown is the last
		// word, and the stop's logs already say it
		return "", "", wipOutcome{unpushed: "factoryd stopped before the pod handed the work over"}
	case errors.Is(err, context.Canceled) && ctx.Err() != nil:
		// the caller gave the ask up: the session ends
		return "", "", wipOutcome{unpushed: "the ask was cut"}
	case errors.As(err, &answer) && answer.code == http.StatusServiceUnavailable:
		return "", "", wipOutcome{unpushed: r.Scrub.String(answer.text)}
	case errors.As(err, &answer) && answer.code == http.StatusConflict:
		// the worker's staging refused the work itself, which the agent
		// can change
		text := r.Scrub.String(answer.text)
		r.wipFailure(ctx, t, s, "ask", text)
		return "", "", wipOutcome{refusal: wipRefused + text, unpushed: text}
	case err != nil:
		text := r.Scrub.String(err.Error())
		r.wipFailure(ctx, t, s, "ask", text)
		return "", "", wipOutcome{unpushed: "the ask of the pod failed: " + text, askFailed: true}
	}
	// no bundle: the tree equals the start's, there is nothing to ship
	return commit, bundle, wipOutcome{}
}

// shipWip pushes the bundle askWip took, and removes it. One interim push
// at a time past the ask: each holds a capped git and the shipped bundle,
// and the container has room for one. The wait has its own bound, so a
// slow push ahead delays a check-in by minutes, not by its session's
// deadline.
func (r *session) shipWip(ctx context.Context, t kernel.Task, s sessionSpec, commit, bundle string) wipOutcome {
	defer os.Remove(bundle) // #nosec G104 -- the shipped bundle's temporary file
	wait := time.NewTimer(wipSlotWait)
	defer wait.Stop()
	select {
	case interimSlot <- struct{}{}:
		defer func() { <-interimSlot }()
	case <-wait.C:
		text := "another interim push held the slot for " + wipSlotWait.String()
		r.wipFailureFresh(ctx, t, s, "queue", text)
		return wipOutcome{unpushed: text}
	case <-ctx.Done():
		return wipOutcome{unpushed: "the wait for the slot was cut"}
	}
	// the bundle is in hand, so the pod and the caller's deadline no
	// longer matter
	return r.landWip(context.WithoutCancel(ctx), t, s, commit, bundle, nil)
}

// landWip is shipWip's push, run in interimSlot within ctx and at most
// wipPushBound. A push whose lease the end push took (endPushed) records
// nothing: the end push holds the work. A push of the tree the branch holds
// lands nothing new and records nothing.
func (r *session) landWip(ctx context.Context, t kernel.Task, s sessionSpec, commit, bundle string, endPushed func() bool) wipOutcome {
	pushCtx, cancel := context.WithTimeout(ctx, wipPushBound)
	defer cancel()
	prev := s.landed.get()
	head, parts, err := r.pushWip(pushCtx, t, s, commit, bundle)
	if err == nil {
		s.landed.set(head)
	}
	rec := context.WithoutCancel(ctx)
	if err != nil {
		text := r.Scrub.String(err.Error())
		if errors.Is(err, errWipLease) && endPushed != nil && endPushed() {
			log.Printf("task %s: session %s: interim push, at the push: the end push took the branch: %s", t.ID, s.id, text)
			return wipOutcome{unpushed: text}
		}
		r.wipFailure(rec, t, s, "push", text)
		if errors.Is(err, worker.ErrPushRefused) {
			// the rules judged the work itself, and the work can
			// change: the refusal is the agent's to act on
			return wipOutcome{refusal: wipRefused + text, unpushed: text}
		}
		return wipOutcome{unpushed: text}
	}
	if head != prev {
		r.record(rec, t.ID, "wip_pushed", map[string]any{"session": s.id, "commit": head})
	}
	return wipOutcome{head: head, parts: parts}
}

// wipRefused leads a refusal of the work the agent gets.
const wipRefused = "factoryd's interim push of your work in progress was refused: "

// wipFailure records one interim push that did not land: logged for the
// human, and a wip_push_failed timeline step for the session's story.
func (r *session) wipFailure(ctx context.Context, t kernel.Task, s sessionSpec, at, text string) {
	log.Printf("task %s: session %s: interim push, at the %s: %s", t.ID, s.id, at, text)
	r.record(ctx, t.ID, "wip_push_failed", map[string]any{"session": s.id, "at": at, "error": text})
}

// wipFailureFresh records a failure on a context that outlives an expired
// one: the timeline's write needs a live context.
func (r *session) wipFailureFresh(ctx context.Context, t kernel.Task, s sessionSpec, at, text string) {
	fresh, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	r.wipFailure(fresh, t, s, at, text)
}

// pushWip guards and pushes the work in progress the pod shipped. The
// scratch repo factoryd builds itself — bare, temporary, fetched by
// name, never touching the sandbox — holds the session's start first:
// the fork's task branch when a past push left one, else the repository's
// main, which a first session starts from. Then it takes the bundle —
// verified as a bundle before anything is taken from it, its pack
// indexed under git's strict object checks — and refuses a WIP that does not descend from
// the session's start, the shape the worker's own /wip builds its WIP
// in: a commit from another history is not the session's work. What it
// pushes is factoryd's own commit, built from the shipped tree alone —
// the start as its only parent, the factory's identity and attribution
// message (wipIdentity, wipMessage) — never the sandbox's commit, whose
// author and message are the agent's to forge. The push rules judge the
// diff start..WIP as they judge the end push's, except the card's line
// bound, which only the end push holds, and a clean diff pushes
// under the bot's login — the fork is the bot's private one, which no
// other login can read or write — a forced refspec: each
// interim push replaces the branch's tip with the newest WIP tree, no
// history kept between check-ins, and the session's end push — which
// lands its own commit the same way — cannot be refused for the
// replacement. The lease expects the head the session's interim pushes
// last landed, else the session's start: a branch some other push moved,
// the session's end push among them, is not replaced. It answers the
// commit it landed and the files it holds.
func (r *session) pushWip(ctx context.Context, t kernel.Task, s sessionSpec, commit, bundle string) (string, wipParts, error) {
	own, err := forge.BareRepo(ctx)
	if err != nil {
		return "", wipParts{}, err
	}
	defer os.RemoveAll(own) // #nosec G104 -- a temporary scratch repository
	login := forge.BasicLogin(r.forgejo.BotUser, r.forgejo.BotPassword)
	fork, branch := r.repoURL(r.forgejo.Fork(s.repo)), sessionfacts.TaskBranch(t)
	// every git call here reads what the sandbox or an earlier push put on
	// a branch: each runs under the address-space cap, with its output capped
	lim := func(maxOut int, stdin io.Reader) forge.GitLimits {
		return forge.GitLimits{Stdin: stdin, MaxOut: maxOut, AddressSpace: wipGitMemory}
	}
	run := func(env []string, args ...string) (string, error) {
		return forge.GitRun(ctx, own, "", env, lim(wipGitOutput, nil), args...)
	}
	fetch := func(remote, ref string) error {
		_, err := forge.GitRun(ctx, own, login, nil, lim(wipGitOutput, nil), "fetch", "-q", remote, "+"+ref+":"+ref)
		return err
	}
	tip := ""
	switch err := fetch(fork, branch); {
	case err == nil:
		if tip, err = run(nil, "rev-parse", "--verify", branch); err != nil {
			return "", wipParts{}, err
		}
		if want := cmp.Or(s.landed.get(), s.startRef); tip != want {
			return "", wipParts{}, fmt.Errorf("%w: the task branch is at %s, not at %s, this session's last push: nothing is pushed", errWipLease, tip, want)
		}
	case strings.Contains(err.Error(), "couldn't find remote ref") && s.landed.get() != "":
		return "", wipParts{}, fmt.Errorf("%w: the task branch is gone, not at %s, this session's last push: nothing is pushed", errWipLease, s.landed.get())
	case strings.Contains(err.Error(), "couldn't find remote ref"):
		// a first push: the fork has no task branch yet, and the card's base
		// branch is the start. A fork Forgejo answers "not found" for is an
		// access refusal, no first push
		if err := fetch(r.repoURL(s.repo), t.BaseBranch()); err != nil {
			return "", wipParts{}, fmt.Errorf("the fork holds no task branch and %s cannot be fetched: %w", t.BaseBranch(), err)
		}
	default:
		return "", wipParts{}, fmt.Errorf("fetch the task branch: %w", err)
	}
	// the header is read and bounded here, in Go, before git sees the file: a
	// body that is no bundle, whatever it says it ships, costs the interim
	// push alone, and a header git would spend seconds on never reaches it
	f, err := os.Open(bundle) // #nosec G304 -- the temporary file postWip made
	if err != nil {
		return "", wipParts{}, err
	}
	defer f.Close()
	size, buf := int64(0), make([]byte, wipHeaderMax)
	if fi, err := f.Stat(); err == nil {
		size = fi.Size()
	}
	n, _ := f.ReadAt(buf, 0)
	hdr, _, ok := bytes.Cut(buf[:n], []byte("\n\n"))
	if !ok {
		return "", wipParts{}, errors.New("the shipped body is no bundle: no header end")
	}
	// the bundle's pack is indexed under git's strict object checks, which
	// a fetch from a bundle does not apply: a lying object never lands.
	// The bundle's own ref line names the WIP, and its prerequisites are
	// the objects fetched above
	if got := bundleCommit(hdr); got != commit {
		return "", wipParts{}, fmt.Errorf("the bundle ships commit %q, not the %s the answer names", got, commit)
	}
	prerequisites := bundlePrerequisites(hdr)
	if len(prerequisites) > wipMaxPrerequisites {
		return "", wipParts{}, fmt.Errorf("the bundle lists %d prerequisites, not the worker's one", len(prerequisites))
	}
	// list-heads reads the header only, so it maps no pack of the repository
	if _, err := run(nil, "bundle", "list-heads", bundle); err != nil {
		return "", wipParts{}, fmt.Errorf("the shipped body is no bundle: %w", err)
	}
	for _, id := range prerequisites {
		if _, err := run(nil, "cat-file", "-e", id+"^{commit}"); err != nil {
			return "", wipParts{}, fmt.Errorf("the bundle builds on commit %s, which neither the task branch nor %s holds: nothing is pushed", id, t.BaseBranch())
		}
	}
	if _, err := forge.GitRun(ctx, own, "", nil, lim(wipGitOutput, io.NewSectionReader(f, int64(len(hdr)+2), size-int64(len(hdr)+2))), "index-pack", "--strict", "--fix-thin", "--stdin"); err != nil {
		return "", wipParts{}, fmt.Errorf("index the shipped bundle: %w", err)
	}
	if _, err := run(nil, "rev-parse", "--verify", "--quiet", commit+"^{commit}"); err != nil {
		return "", wipParts{}, fmt.Errorf("the bundle ships no commit %s: %w", commit, err)
	}
	if _, err := run(nil, "merge-base", "--is-ancestor", s.startRef, commit); err != nil {
		return "", wipParts{}, fmt.Errorf("the shipped WIP %s does not descend from the session's start %s: nothing is pushed", commit, s.startRef)
	}
	if err := checkShippedSize(ctx, own, commit, s.startRef, lim); err != nil {
		return "", wipParts{}, err
	}
	tree, err := run(nil, "rev-parse", commit+"^{tree}")
	if err != nil {
		return "", wipParts{}, err
	}
	g := rulesGit{ctx}
	if tip != "" {
		// the first push fetched the base branch as its start; a later one
		// reads it for the parts, which are information, never a reason to refuse
		_ = fetch(r.repoURL(s.repo), t.BaseBranch())
		if tipTree, err := run(nil, "rev-parse", tip+"^{tree}"); err == nil && tipTree == tree {
			// the branch holds this tree: an earlier push landed it
			return tip, listWipParts(g, own, t.BaseBranch(), s.startRef, tip), nil
		}
	}
	// the pushed commit is factoryd's own: the shipped tree, the start as
	// its only parent, the factory's identity and message — never the
	// sandbox's commit, whose message gives the commits it reverts and no word more
	shipped, err := run(nil, "show", "-s", "--format=%B", commit)
	if err != nil {
		return "", wipParts{}, err
	}
	head, err := run(wipIdentity, "commit-tree", tree, "-p", s.startRef, "-m", wipMessage(t, s, forge.RevertedBy(shipped)))
	if err != nil {
		return "", wipParts{}, err
	}
	// no line bound: the merge gate measures the card's final diff
	parts := listWipParts(g, own, t.BaseBranch(), s.startRef, head)
	trunk := mergesAlso(t)
	if trunk != "" {
		if err := fetch(r.repoURL(s.repo), trunk); err != nil {
			return "", wipParts{}, fmt.Errorf("%s cannot be fetched: %w", trunk, err)
		}
	}
	if err := worker.RefuseWorkflowDirChange(g, own, s.startRef, trunk, head); err != nil {
		return "", wipParts{}, err
	}
	if err := worker.RefuseMisnamedMigrations(g, s.policy.Risk.MigrationGlobs(), own, s.startRef, trunk, head); err != nil {
		return "", wipParts{}, err
	}
	if err := worker.RefuseRemovingMigrations(g, own, s.startRef, trunk, head); err != nil {
		return "", wipParts{}, err
	}
	if err := worker.RefusePinChange(g, s.pins, own, s.startRef, "", head); err != nil {
		return "", wipParts{}, err
	}
	if _, err := forge.GitRun(ctx, own, login, nil, lim(wipGitOutput, nil), "push", "-q", "--force-with-lease=refs/heads/"+branch+":"+tip, fork, head+":refs/heads/"+branch); err != nil {
		if strings.Contains(err.Error(), "(stale info)") {
			return "", wipParts{}, fmt.Errorf("%w: %w", errWipLease, err)
		}
		return "", wipParts{}, err
	}
	return head, parts, nil
}

// listWipParts lists the files the work changes, a move at its new path,
// against the merge base of the card's base branch and the work, the card's
// diff, else against the start when that branch is not there to read. A failed
// listing lists none, never an error.
func listWipParts(g worker.PushGit, own, base, start, head string) wipParts {
	from := start
	if mb, err := g.Git(own, "merge-base", base, head); err == nil && mb != "" {
		from = mb
	}
	out, err := g.Git(own, "diff", "--numstat", "-z", "-M", from, head)
	if err != nil {
		log.Printf("list the interim push's files: %v", err)
		return wipParts{}
	}
	var all []wipPart
	entries := strings.Split(out, "\x00")
	for i := 0; i < len(entries); i++ {
		f := strings.SplitN(entries[i], "\t", 3)
		if len(f) != 3 {
			continue
		}
		path := f[2]
		// a move's record holds no path: its old and new paths follow
		if path == "" && i+2 < len(entries) {
			path = entries[i+2]
			i += 2
		}
		added, _ := strconv.Atoi(f[0])
		deleted, _ := strconv.Atoi(f[1])
		all = append(all, wipPart{Path: textutil.Truncate(path, wipPartPath), Lines: added + deleted})
	}
	slices.SortStableFunc(all, func(a, b wipPart) int { return cmp.Compare(b.Lines, a.Lines) })
	n := min(len(all), wipPartsMax)
	return wipParts{list: all[:n], more: len(all) - n}
}

// The bounds on what a pod ships, all far above any card's real work (a
// card's diff plans at hundreds of lines).
// wipPushBound bounds the push of a bundle already in hand.
const wipPushBound = 2 * time.Minute

const (
	// wipPartsMax bounds the files a stop names, wipPartPath each path of
	// them in bytes.
	wipPartsMax = 40
	wipPartPath = 160
	// wipMaxPrerequisites bounds the prerequisites of a bundle: the
	// worker's is one, the session's start.
	wipMaxPrerequisites = 16
	// wipHeaderMax bounds the bundle header read from the file.
	wipHeaderMax = 64 << 10
	// wipGitOutput bounds a git call whose answer is an id, a flag or a
	// one-line failure.
	wipGitOutput = 4 << 10
	// wipRulesOutput bounds the push rules' listings: a diff's file names
	// or a directory's top-level entries, a few MiB at 100,000 entries.
	wipRulesOutput = 8 << 20
	// wipListOutput bounds the list of shipped objects: about 100,000.
	wipListOutput = 4 << 20
	// wipMaxObject bounds one shipped object: a file this size is no
	// card's source, and git inflates and diffs it whole.
	wipMaxObject = 8 << 20
	// wipMaxTree bounds one shipped directory: about 50,000 entries.
	wipMaxTree = 2 << 20
	// wipTreeOutput bounds the listing of the whole tree: 50,000 entries
	// at about 100 bytes.
	wipTreeOutput = 8 << 20
	// wipMaxEntries bounds the files of the shipped tree.
	wipMaxEntries = 50000
	// wipMaxTotal bounds the shipped objects together, and the blobs of the
	// shipped tree together: four times the bundle cap.
	wipMaxTotal = 64 << 20
	// wipGitMemory is the address space any git call on shipped bytes may
	// map. These share the container's 1 GiB with the children of other
	// kinds (k8s/factoryd.yaml): factoryd's own peak (121 MiB
	// observed), the 16 MiB body, one capped child at a time in the whole
	// process (GitRun's slot), and the GitHub exports' git, which is not
	// capped: an export reads the factory's own repositories (a fetch of a
	// 186 MiB repository peaked at 100 MiB). 121 + 16 + 192 + 100 =
	// 429 MiB. The largest legitimate child measured was 45 MiB: a
	// real pack needs the pack in flight, the 32 MiB delta base cache and
	// one inflated object. pack.threads=1 (gitConfig) is needed under the
	// cap: each extra thread maps a stack and an arena.
	wipGitMemory = 192 << 20
)

// checkShippedSize refuses work no card makes before any diff or listing
// reads it: it lists the objects the commit adds past the start, reads
// their sizes from their headers, and holds each to wipMaxObject
// (wipMaxTree for a directory) and the sum to wipMaxTotal. A list or a
// size output past its cap is itself too large.
func checkShippedSize(ctx context.Context, own, commit, start string, lim func(int, io.Reader) forge.GitLimits) error {
	tooLarge := func(why string) error {
		return fmt.Errorf("the shipped work is too large (%s)", why)
	}
	list, err := forge.GitRun(ctx, own, "", nil, lim(wipListOutput, nil), "rev-list", "--objects", "--no-object-names", commit, "^"+start)
	if errors.Is(err, forge.ErrGitOutput) {
		return tooLarge("more than 100,000 new objects")
	}
	if err != nil {
		return err
	}
	sizes, err := forge.GitRun(ctx, own, "", nil, lim(wipListOutput, strings.NewReader(list+"\n")), "cat-file", "--batch-check=%(objecttype) %(objectsize)")
	if errors.Is(err, forge.ErrGitOutput) {
		return tooLarge("more than 100,000 new objects")
	}
	if err != nil {
		return err
	}
	total := 0
	for line := range strings.SplitSeq(sizes, "\n") {
		typ, n, _ := strings.Cut(line, " ")
		size, err := strconv.Atoi(n)
		if err != nil {
			return fmt.Errorf("the shipped objects' sizes: %q", line)
		}
		if size > wipMaxObject || typ == "tree" && size > wipMaxTree {
			return tooLarge(fmt.Sprintf("a %s of %d bytes", typ, size))
		}
		total += size
	}
	if total > wipMaxTotal {
		return tooLarge(fmt.Sprintf("%d bytes of new objects", total))
	}
	// the tree as checked out: one object can stand for many paths
	files, err := forge.GitRun(ctx, own, "", nil, lim(wipTreeOutput, nil), "ls-tree", "-r", "-l", "-z", commit)
	if errors.Is(err, forge.ErrGitOutput) {
		return tooLarge("a tree listing past its bound")
	}
	if err != nil {
		return err
	}
	entries, blobs := 0, 0
	for entry := range strings.SplitSeq(files, "\x00") {
		if entry == "" {
			continue
		}
		meta, _, _ := strings.Cut(entry, "\t")
		fields := strings.Fields(meta)
		if len(fields) != 4 {
			return fmt.Errorf("the shipped tree's listing: %q", entry)
		}
		entries++
		if n, err := strconv.Atoi(fields[3]); err == nil {
			blobs += n
		}
	}
	if entries > wipMaxEntries || blobs > wipMaxTotal {
		return tooLarge(fmt.Sprintf("a tree of %d files and %d bytes", entries, blobs))
	}
	return nil
}

// bundlePrerequisites are the commit ids a bundle header lists as the
// objects its pack builds on: its lines that start with a dash. A line
// that holds no commit id is skipped; index-pack judges the pack.
func bundlePrerequisites(header []byte) []string {
	var ids []string
	for line := range strings.SplitSeq(string(header), "\n") {
		if id, _, _ := strings.Cut(strings.TrimPrefix(line, "-"), " "); strings.HasPrefix(line, "-") && wipCommitID.MatchString(strings.ToLower(id)) {
			ids = append(ids, strings.ToLower(id))
		}
	}
	return ids
}

// bundleCommit is the commit a bundle header's ref line names for
// refs/heads/wip, or "".
func bundleCommit(header []byte) string {
	for _, line := range strings.Split(string(header), "\n") {
		if id, ref, ok := strings.Cut(line, " "); ok && ref == "refs/heads/wip" {
			return id
		}
	}
	return ""
}

// rulesGit is the push rules' git (PushGit) over factoryd's own: the
// capped, hardened git call, with none of factoryd's environment, as PushGit's
// doc names the interim push's git.
type rulesGit struct{ ctx context.Context }

// rulesLimits caps the rules' calls on shipped objects: memory, and an
// output that fails rather than reads cut off.
var rulesLimits = forge.GitLimits{MaxOut: wipRulesOutput, AddressSpace: wipGitMemory}

func (g rulesGit) Git(dir string, args ...string) (string, error) {
	return forge.GitRun(g.ctx, dir, "", nil, rulesLimits, args...)
}

func (g rulesGit) RunGit(dir string, env []string, args ...string) (string, error) {
	return forge.GitRun(g.ctx, dir, "", env, rulesLimits, args...)
}

// wipIdentity and wipMessage are the identity and message of every
// commit the interim push writes: the commit factoryd builds from the
// shipped tree (pushWip) — the attribution (forge_forgejo.go) of a
// work-in-progress commit, as the worker's end push writes its own.
var wipIdentity = []string{
	"GIT_AUTHOR_NAME=factory-agent", "GIT_AUTHOR_EMAIL=factory-agent@factory.local",
	"GIT_COMMITTER_NAME=factory-wip", "GIT_COMMITTER_EMAIL=" + wipEmail,
}

// wipEmail is the committer of every interim commit, which no worker
// commit shares: the committer alone says who made a commit.
const wipEmail = "factory-wip@factory.local"

// wipMessage is the interim push's commit message. [skip ci] keeps
// Forgejo Actions from running on it, a push or a pull request's
// synchronize alike (its SKIP_WORKFLOW_STRINGS): no gate judges an interim
// commit, so its checks would be spent for nothing.
func wipMessage(t kernel.Task, s sessionSpec, reverted []string) string {
	return forge.Attribution{Role: "agent", Task: t.ID, Session: s.id, Human: t.Author}.Message(forge.RevertLines("factory task "+t.ID+": work in progress [skip ci]", reverted))
}

// pushBrief delivers the session's brief: its handover note, "" for none,
// the parent's working state when carry holds one, the opened proofs the
// worker writes into the clone and the issue's images. The worker holds
// its conversation's start for it. It reports whether the brief is settled:
// the worker has it, or answered that it takes none any more.
func (r *session) pushBrief(ctx context.Context, workerStop <-chan struct{}, taskID, ns, pod, token, handover, digest string, carry *sessionfacts.CarryState, proofs, dropped []harness.ProofFile, images []harness.IssueImage) bool {
	push := harness.BriefPush{Handover: handover, Digest: digest, Proofs: proofs, Dropped: dropped, Images: images}
	if carry != nil {
		push.Prior, push.Files = &carry.Prior, carry.Files
	}
	err := r.postWorkerUntil(ctx, workerStop, ns, pod, token, "/brief", push, checkinBriefWait)
	if err != nil && !errors.Is(err, errWorkerStop) {
		log.Printf("task %s: deliver the brief: %v", taskID, err)
	}
	return err == nil || postFinal(err)
}

// postWorkerUntil posts to the worker's message endpoint until it answers:
// the endpoint comes up only once the pod's clone and prepare are done, so
// a first post can meet connection refused. It gives up at ctx's end, a
// stopping factoryd, a post no retry changes (postFinal), or wait after
// the first try, with the last error said.
func (r *session) postWorkerUntil(ctx context.Context, workerStop <-chan struct{}, ns, pod, token, path string, body any, wait time.Duration) error {
	end := time.Now().Add(wait)
	var err error
	for {
		if err = r.postWorker(ctx, ns, pod, token, path, body); err == nil || postFinal(err) {
			return err
		}
		pause := min(r.startPoll, time.Until(end))
		if pause <= 0 {
			return err
		}
		timer := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-workerStop:
			timer.Stop()
			return errWorkerStop
		case <-timer.C:
		}
	}
}

// postWorkerWip is postWorkerUntil's sibling for the ask whose answer is
// a body: it POSTs the running worker's /wip with the session's bearer
// until it answers, and hands back the WIP commit the answer names in its
// Wip-Commit header with the path of a temporary file that holds the
// bundle, streamed under wipBundleCap and never held in memory; the caller
// removes it. A 204 answer ships nothing: no commit, no error. The
// endpoint was up at the session's brief and the pod runs on through a
// check-in, so unlike the brief's delivery no answer is waited out: an
// answered refusal, of any status, or a timed-out ask is final — the
// interim push is given up, not retried — and only a transport that has
// not answered is retried until wait, as postWorkerUntil retries it.
func (r *session) postWorkerWip(ctx context.Context, workerStop <-chan struct{}, ns, pod, token, path string, wait time.Duration) (string, string, error) {
	end := time.Now().Add(wait)
	var commit, bundle string
	var err error
	for {
		commit, bundle, err = r.postWip(ctx, ns, pod, token, path)
		var answer *workerAnswer
		if err == nil || postFinal(err) || errors.As(err, &answer) || errors.Is(err, context.DeadlineExceeded) {
			return commit, bundle, err
		}
		pause := min(r.startPoll, time.Until(end))
		if pause <= 0 {
			return commit, bundle, err
		}
		timer := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", "", ctx.Err()
		case <-workerStop:
			timer.Stop()
			return "", "", errWorkerStop
		case <-timer.C:
		}
	}
}

// wipCommitHeader names the commit the worker's /wip answer ships in its
// body's bundle.
const wipCommitHeader = "Wip-Commit"

// wipCommitID is the shape of a commit id the pod may name: it reaches
// git's arguments, so nothing else passes.
var wipCommitID = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// wipBundleCap bounds the bundle one /wip answer may ship, as the worker
// bounds the record a check-in hands factoryd. wipAskTimeout bounds one
// ask, which the worker answers by staging a commit: a worker that hangs
// costs one ask, not the check-in. A var, so a test hangs it shorter.
const wipBundleCap = 16 << 20

var wipAskTimeout = 30 * time.Second

// postWip posts one /wip to the running worker's endpoint and reads its
// answer: the WIP commit from the header, the bundle streamed from the body
// into a temporary file.
func (r *session) postWip(ctx context.Context, ns, pod, token, path string) (string, string, error) {
	ip, err := r.kube.PodIP(ctx, ns, pod)
	if errors.Is(err, kube.ErrPodEnded) {
		return "", "", fmt.Errorf("%w: %w", harness.ErrNotRunning, err)
	}
	if err != nil {
		return "", "", fmt.Errorf("pod address: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, wipAskTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+net.JoinHostPort(ip, strconv.Itoa(r.cfg.WorkerPort))+path, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := workerReads.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	commit := resp.Header.Get(wipCommitHeader)
	badAnswer := func(n int64) error {
		return &workerAnswer{code: resp.StatusCode, text: fmt.Sprintf("the /wip answer names commit %q over %d bytes of bundle", textutil.Truncate(commit, 80), n)}
	}
	switch {
	case resp.StatusCode == http.StatusNoContent:
		return "", "", nil // the tree equals the start's: nothing to ship
	case resp.StatusCode != http.StatusOK:
		text, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<10))
		return "", "", &workerAnswer{code: resp.StatusCode, text: textutil.Truncate(string(bytes.TrimSpace(text)), 400)}
	case !wipCommitID.MatchString(commit):
		return "", "", badAnswer(0)
	}
	f, err := os.CreateTemp("", "wip-*.bundle")
	if err != nil {
		return "", "", err
	}
	n, err := io.Copy(f, io.LimitReader(resp.Body, wipBundleCap+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && (n == 0 || n > wipBundleCap) {
		err = badAnswer(n)
	}
	if err != nil {
		os.Remove(f.Name()) // #nosec G104 -- the temporary file of a refused answer
		return "", "", err
	}
	return commit, f.Name(), nil
}
