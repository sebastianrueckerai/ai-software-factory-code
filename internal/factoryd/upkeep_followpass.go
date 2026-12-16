package factoryd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	pins "github.com/sebastianrueckerai/ai-software-factory-code"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/follow"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// FollowMoves starts and finds the moves of the follow routine, a Temporal
// workflow follow/<project>/<part> each.
type FollowMoves interface {
	StartFollowMove(ctx context.Context, in FollowMoveInput) error
	// RunningFollowMove is the move of project's part that runs, if one does.
	RunningFollowMove(ctx context.Context, project, part string) (FollowMoveInput, bool, error)
}

// FollowDeps are what a move reads and writes beside the runner's own: the
// workflow that runs it, the cards that stand, the alerts that fired and
// the dependencies' probes.
type FollowDeps struct {
	Moves FollowMoves
	Cards interface {
		StandingQuestion(ctx context.Context, repository, marker string) (kernel.Task, bool, error)
	}
	Alerts AlertRowReader
	// Chain judges a commit of main by the rule of the chain poller's head
	// (ChainPoller.CommitVerdict)
	Chain interface {
		CommitVerdict(ctx context.Context, repository, sha string) (verdict string, findings []string, err error)
	}
	// Probe runs one pass of the dependency probes and answers each failing
	// one with its error.
	Probe func(ctx context.Context) []string
}

// followMarker starts the ask of a failure card, which a standing question
// finds.
const followMarker = "The follow move of "

// followCardMarker is the part of the ask of part's failure card that a
// standing question finds.
func followCardMarker(part string) string { return followMarker + "part " + part + " failed" }

// followBranch is the branch of attempt n of the move of part to the target
// the changes make: factory/follow-<part>-<10 hex of the changes>, with -<n>
// from the second attempt on.
func followBranch(part string, changes map[string][]byte, attempt int) string {
	h := sha256.New()
	for _, p := range slices.Sorted(maps.Keys(changes)) {
		fmt.Fprintf(h, "%s\x00%d\x00", p, len(changes[p]))
		h.Write(changes[p])
	}
	b := "factory/follow-" + part + "-" + hex.EncodeToString(h.Sum(nil))[:10]
	if attempt > 1 {
		b += "-" + strconv.Itoa(attempt)
	}
	return b
}

// followPass is a run of a pull-request routine of pass follow: one move of
// the project's parts to the upstream lists, a program's work that starts
// no session. It answers the run's outcome and its report line. A move in
// flight holds the run, and so does a failure card whose move may still be
// in the cluster: one move at a time, so a failed judgment has one cause.
// A part waits while its card does, and while the part it needs is behind.
// The run opens the pull request of the first other part that is behind,
// whose target has no attempt yet, and starts the workflow that carries it
// to its merge and its judgment.
func (r *upkeep) followPass(ctx context.Context, p kernel.Project, rt policy.Routine, run int) (outcome, note string, err error) {
	if r.Follow == nil {
		return "", "", terminalError("routine %s: the follow pass needs a factoryd wired for it, and this one is not", rt.Name)
	}
	defer r.followLock(p)()
	flight, asking, err := r.followMoves(ctx, p)
	switch {
	case err != nil:
		return "", "", err
	case flight != nil:
		return "held", fmt.Sprintf("held: the move of part %s runs, pull request #%d", flight.Part, flight.PR), nil
	}
	tree, err := r.followBehind(ctx, p)
	if err != nil {
		return "", "", err
	}
	waits := map[string]string{}
	for _, mv := range asking {
		waits[mv.Part] = fmt.Sprintf("part %s waits for a human on pull request #%d", mv.Part, mv.PR)
	}
	parts := r.cfg.Policy().Projects[p.Name].Parts
	for _, part := range parts {
		if part.Lane == policy.LaneHand || waits[part.Name] != "" {
			continue
		}
		card, standing, err := r.Follow.Cards.StandingQuestion(ctx, p.Repository, followCardMarker(part.Name))
		if err != nil {
			return "", "", err
		}
		if !standing {
			continue
		}
		c, err := r.store.NewestAskCase(ctx, card.ID)
		if err != nil {
			return "", "", err
		}
		if held, _ := c.Facts[factFollowHeld].(bool); !held {
			return "held", fmt.Sprintf("held: the failure card %s is open, and the cluster may still run its move: answer it, and the next run goes on", ShownName(card)), nil
		}
		if gone, err := r.followTargetGone(ctx, p, tree, card, part.Name); err != nil {
			return "", "", err
		} else if !gone {
			waits[part.Name] = fmt.Sprintf("part %s waits for the failure card %s", part.Name, ShownName(card))
		}
	}
	behind := map[string]bool{}
	for _, res := range tree.results {
		behind[res.Part.Name] = res.Behind() > 0
	}
	blocked := func(part policy.Part) string {
		switch {
		case waits[part.Name] != "":
			return waits[part.Name]
		case behind[part.Needs]:
			return fmt.Sprintf("part %s waits for part %s, which is behind", part.Name, part.Needs)
		}
		return ""
	}
	var waited, tried []string
	for _, res := range tree.results {
		if why := blocked(res.Part); behind[res.Part.Name] && why != "" {
			waited = append(waited, why)
		}
	}
	repo := p.Repo()
	for _, res := range tree.results {
		if !behind[res.Part.Name] || blocked(res.Part) != "" {
			continue
		}
		branch := followBranch(res.Part.Name, res.Changes, 1)
		pr, err := r.forgejo.FindPullRequestByHead(ctx, repo.Owner, repo.Name, kernel.MainBranch, r.forgejo.Fork(repo), branch)
		if err != nil {
			return "", "", err
		}
		if pr != nil && pr.State != "open" {
			tried = append(tried, res.Part.Name)
			continue
		}
		if line, err := r.storeLacks(ctx, tree, res); err != nil || line != "" {
			return "no change", line, err
		}
		in, err := r.startMove(ctx, p, rt, run, res, branch, pr)
		if err != nil {
			return "", "", err
		}
		return "reported", strings.Join(append([]string{moveLine(in)}, waited...), "; "), nil
	}
	if len(waited)+len(tried) == 0 {
		line := "nothing is behind"
		if hand := countLane(parts, policy.LaneHand); hand > 0 {
			line += fmt.Sprintf("; parts of the hand lane: %d", hand)
		}
		return "no change", line, nil
	}
	count := textutil.Plural(len(waited)+len(tried), "part", "parts")
	if len(tried) > 0 {
		waited = append(waited, fmt.Sprintf("the target of %s has its attempt already, and a newer version of the lists makes a new target", strings.Join(tried, ", ")))
	}
	return "no change", fmt.Sprintf("%s behind, and none moves: %s", count, strings.Join(waited, "; ")), nil
}

// followLock takes project p's follow lock and answers its release.
func (r *upkeep) followLock(p kernel.Project) func() {
	lock, _ := r.followLocks.LoadOrStore(p.Repository, &sync.Mutex{})
	lock.(*sync.Mutex).Lock()
	return lock.(*sync.Mutex).Unlock
}

// followMoves are the moves of project p that run: the one in flight, if
// one is, and those that ask a human to merge. A move is in flight from its
// start to its end, except while its pull request of the human lane waits for
// a human's merge: none of it is in the cluster then, nor about to be.
func (r *upkeep) followMoves(ctx context.Context, p kernel.Project) (flight *FollowMoveInput, asking []FollowMoveInput, err error) {
	repo := p.Repo()
	for _, part := range r.cfg.Policy().Projects[p.Name].Parts {
		if part.Lane == policy.LaneHand {
			continue
		}
		mv, running, err := r.Follow.Moves.RunningFollowMove(ctx, p.Name, part.Name)
		if err != nil {
			return nil, nil, err
		}
		if !running {
			continue
		}
		if mv.Lane == policy.LaneHuman {
			pr, err := r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, mv.PR)
			if err != nil {
				return nil, nil, err
			}
			if !pr.Merged {
				asking = append(asking, mv)
				continue
			}
		}
		return &mv, nil, nil
	}
	return nil, asking, nil
}

// FollowFlight is why a move of repository's project may not go into the
// cluster now, "" when it may: the move of another part is in flight. A
// human's Merge of a waiting move asks it first.
func (r *upkeep) FollowFlight(ctx context.Context, repository string) (string, error) {
	if r.Follow == nil {
		return "", errors.New("this factoryd runs no follow routine")
	}
	name, _, ok := r.cfg.Policy().ProjectOf(repository)
	if !ok {
		return "", fmt.Errorf("no project has the repository %s", repository)
	}
	p, ok, err := r.Routines.Project(ctx, name)
	if err != nil || !ok {
		return "", errors.Join(err, fmt.Errorf("no project %s in the store", name))
	}
	flight, _, err := r.followMoves(ctx, p)
	if err != nil || flight == nil {
		return "", err
	}
	return fmt.Sprintf("the move of part %s is in the cluster and not yet judged, pull request #%d: merge this one once it ended, so each judgment has one cause", flight.Part, flight.PR), nil
}

// mainTree is main's tree as the follow program reads it: its head, its
// files, the result of each part and the store the program read.
type mainTree struct {
	head    string
	files   map[string][]byte
	results []follow.Result
	store   storeReader
}

// storeReader is the store as the program reads it: a file image or a copy
// it lacks is answered as offline, so the program still answers for every
// part. storeLacks names what is missing.
type storeReader struct{ follow.HTTPStore }

func (s storeReader) FileImageDigest(archive, tag string) (string, error) {
	d, err := s.HTTPStore.FileImageDigest(archive, tag)
	if err != nil {
		return "", follow.ErrOffline
	}
	return d, nil
}

func (s storeReader) FileCopy(f pins.File) ([]byte, error) {
	b, err := s.HTTPStore.FileCopy(f)
	if err != nil {
		return nil, follow.ErrOffline
	}
	return b, nil
}

// followBehind runs the follow program over main's tree as the bot.
func (r *upkeep) followBehind(ctx context.Context, p kernel.Project) (mainTree, error) {
	repo := p.Repo()
	head, err := r.forgejo.BranchHeadSHA(ctx, repo.Owner, repo.Name, kernel.MainBranch)
	if err != nil {
		return mainTree{}, fmt.Errorf("main's head: %w", err)
	}
	files, err := r.forgejo.TreeFiles(ctx, repo, head)
	if err != nil {
		return mainTree{}, err
	}
	store := storeReader{r.followStore()}
	results, err := follow.Run(files, r.cfg.Policy().Projects[p.Name].Parts, store)
	if err != nil {
		return mainTree{}, terminalError("the follow program refuses main at %s:\n%v", textutil.ShortSHA(head), err)
	}
	return mainTree{head, files, results, store}, nil
}

// followStoreTries is how often the store is asked for one object, with
// followStoreWait between the tries, before the run ends with the answer it got.
var (
	followStoreTries = 3
	followStoreWait  = 5 * time.Second
)

// storeLacks is "" when the store holds every reference part res moves to,
// else the report line that names the first one it lacks: the bump copies
// each new version into the store before its pull request, and a reference
// the copy did not reach has no pull request to move to.
func (r *upkeep) storeLacks(ctx context.Context, tree mainTree, res follow.Result) (string, error) {
	targets, err := follow.Targets(tree.files, res.Moves)
	if err != nil {
		return "", terminalError("the follow program refuses main at %s: %v", textutil.ShortSHA(tree.head), err)
	}
	line := func(key, what string) string {
		return fmt.Sprintf("part %s: the store lacks %s, which %s moves to: the bump's copy did not run for it, so no pull request opens", res.Part.Name, what, key)
	}
	for _, t := range targets {
		err, stop := r.storeHolds(ctx, tree.store.HTTPStore, t)
		switch {
		case stop != nil:
			return "", stop
		case errors.Is(err, follow.ErrMissing):
			return line(t.Key, t.Path), nil
		case err != nil:
			return fmt.Sprintf("part %s: the store did not answer for %s after %d tries, and the last answer was %v: no pull request opens", res.Part.Name, t.Path, followStoreTries, err), nil
		}
	}
	return "", nil
}

// storeHolds is the store's answer for t (follow.HTTPStore.Holds): it asks
// up to followStoreTries times while the answer is neither nil nor
// follow.ErrMissing. stop is the wait's error when the run ends meanwhile.
func (r *upkeep) storeHolds(ctx context.Context, s follow.HTTPStore, t follow.Target) (answer, stop error) {
	for try := 1; ; try++ {
		if answer = s.Holds(t); answer == nil || errors.Is(answer, follow.ErrMissing) || try == followStoreTries {
			return answer, nil
		}
		if err := r.pause(ctx, followStoreWait); err != nil {
			return answer, err
		}
	}
}

func countLane(parts []policy.Part, lane string) int {
	n := 0
	for _, p := range parts {
		if p.Lane == lane {
			n++
		}
	}
	return n
}

// followStore is the store of the outside files and images, which the bot
// reads as it reads the code.
func (r *upkeep) followStore() follow.HTTPStore {
	return follow.HTTPStore{Base: r.forgejo.BaseURL, User: r.forgejo.BotUser, Password: r.forgejo.BotPassword, Client: r.forgejo.HTTP}
}

// moveLine is the report line of a move that started.
func moveLine(in FollowMoveInput) string {
	first := in.Moves[0]
	if more := len(in.Moves) - 1; more > 0 {
		first += fmt.Sprintf(" and %s more", textutil.Plural(more, "other move", "other moves"))
	}
	return fmt.Sprintf("part %s (%s): %s, pull request #%d", in.Part, in.Lane, first, in.PR)
}

// movesText is the moves as every text for a human lists them: each key with
// its before and after once, in the order of the first, with the count of
// places when the same move stands in more than one. Twelve references of
// three images read as three lines.
func movesText(moves []follow.Move) []string {
	var out []string
	count := map[string]int{}
	index := map[string]int{}
	for _, m := range moves {
		line := fmt.Sprintf("%s: %s to %s", m.Key, m.Before, m.After)
		if count[line]++; count[line] == 1 {
			index[line] = len(out)
			out = append(out, line)
		}
	}
	for line, n := range count {
		if n > 1 {
			out[index[line]] = fmt.Sprintf("%s (%d places)", line, n)
		}
	}
	return out
}

// startMove carries part res of project p to its pull request, unless
// adopt names the open one of an attempt that stopped before its workflow
// started, and starts the workflow that moves it on.
func (r *upkeep) startMove(ctx context.Context, p kernel.Project, rt policy.Routine, run int, res follow.Result, branch string, adopt *forge.PullRequestRef) (FollowMoveInput, error) {
	repo, fork := p.Repo(), r.forgejo.Fork(p.Repo())
	in := FollowMoveInput{Project: p.Name, Routine: rt.Name, Run: run, Part: res.Part.Name, Lane: res.Part.Lane, Notes: res.Part.Notes, After: res.Part.After}
	in.Moves = movesText(res.Moves)
	if adopt != nil {
		if err := r.adoptable(ctx, repo, fork, adopt, res.Changes); err != nil {
			return in, err
		}
		in.PR, in.Head = adopt.Number, adopt.HeadSHA
	} else {
		if err := r.forgejo.EnsureFork(ctx, repo); err != nil {
			return in, err
		}
		if err := r.forgejo.SyncFork(ctx, fork); err != nil {
			return in, err
		}
		changes, err := fileChanges(ctx, r.forgejo, fork, kernel.MainBranch, res.Changes, nil)
		if err != nil {
			return in, err
		}
		title := "Follow the lists: part " + res.Part.Name
		head, err := r.forgejo.CommitFiles(ctx, fork.Owner, fork.Name, kernel.MainBranch, branch, forge.Attribution{Role: "follow"}, title, changes)
		if err != nil {
			return in, err
		}
		in.Head = head
		pr, err := r.forgejo.CreatePullRequest(ctx, repo.Owner, repo.Name, fork.Owner+":"+branch, kernel.MainBranch, title, followBody(in))
		if err != nil {
			return in, errors.Join(err, r.forgejo.DeleteBranch(context.WithoutCancel(ctx), fork.Owner, fork.Name, branch))
		}
		in.PR = pr.Number
	}
	return in, r.Follow.Moves.StartFollowMove(ctx, in)
}

// followBody is the text of a move's pull request.
func followBody(in FollowMoveInput) string {
	var b strings.Builder
	fmt.Fprintf(&b, "The follow routine moves part %s, lane %s, to the versions of the upstream lists.\n\n", in.Part, in.Lane)
	for _, m := range in.Moves {
		b.WriteString("- " + m + "\n")
	}
	if in.Notes != "" {
		b.WriteString("\nRelease notes: " + in.Notes + "\n")
	}
	if in.Lane == policy.LaneAlone {
		b.WriteString("\nThe factory merges it once its checks are green, and judges the merge.\n")
	} else {
		b.WriteString("\nA human merges it or closes it. Closing it leaves the part until its next version.\n")
	}
	return b.String()
}

// adoptable refuses an open pull request of an attempt whose head is not what
// the program writes for the target: its files are not exactly the changes,
// or a file differs in a byte. Such a head was pushed by someone else.
func (r *upkeep) adoptable(ctx context.Context, repo, fork kernel.Repo, pr *forge.PullRequestRef, changes map[string][]byte) error {
	files, err := r.forgejo.PullRequestFiles(ctx, repo.Owner, repo.Name, pr.Number)
	if err != nil {
		return err
	}
	var names []string
	for _, f := range files {
		names = append(names, f.Filename)
	}
	slices.Sort(names)
	if !slices.Equal(names, slices.Sorted(maps.Keys(changes))) {
		return terminalError("pull request #%d of the attempt changes %v, and the program writes %v for this target: close it, and the next run opens its own", pr.Number, names, slices.Sorted(maps.Keys(changes)))
	}
	for path, want := range changes {
		got, err := r.forgejo.FileAt(ctx, fork.Owner, fork.Name, pr.HeadSHA, path)
		if err != nil {
			return err
		}
		if !bytes.Equal(got, want) {
			return terminalError("pull request #%d of the attempt holds another %s than the program writes for this target: close it, and the next run opens its own", pr.Number, path)
		}
	}
	return nil
}

// headVet refuses a pull request whose head is not the commit the pass
// pushed: a push to the branch after the checks ran would ride in with them.
func headVet(want string) func(forge.PullRequestRef) string {
	return func(pr forge.PullRequestRef) string {
		if pr.HeadSHA != want {
			return fmt.Sprintf("the head of pull request #%d is %s, and the pass pushed %s: a push since then is not checked", pr.Number, textutil.ShortSHA(pr.HeadSHA), textutil.ShortSHA(want))
		}
		return ""
	}
}
