package factoryd

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.temporal.io/sdk/temporal"

	"go.temporal.io/sdk/activity"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// bumpDigest points the one pinned reference to image in a manifest at
// digest, and changes nothing else.
func bumpDigest(content []byte, image, digest string) ([]byte, error) {
	ref, old, err := PinnedRef(content, image)
	if err != nil {
		return nil, err
	}
	return bytes.Replace(content, []byte(ref), []byte(strings.TrimSuffix(ref, old)+digest), 1), nil
}

// commitValue is factoryd's FACTORY_COMMIT in its manifest, the commit
// its images come from, which the schema copier orders its build by.
var commitValue = regexp.MustCompile(`(- name: FACTORY_COMMIT\n\s+value: )"[0-9a-f]{40}"`)

// setCommit points factoryd's FACTORY_COMMIT in its manifest at sha, the
// commit whose images the roll pins, and changes nothing else.
func setCommit(content []byte, sha string) ([]byte, error) {
	if n := len(commitValue.FindAll(content, -1)); n != 1 {
		return nil, fmt.Errorf("%d FACTORY_COMMIT values, want exactly 1", n)
	}
	return commitValue.ReplaceAll(content, []byte(`${1}"`+sha+`"`)), nil
}

func rollTarget(name string) (RollTarget, bool) {
	for _, t := range RollTargets {
		if t.Name == name {
			return t, true
		}
	}
	return RollTarget{}, false
}

// RollStatusContext is the commit-status context the roller reports its
// verdict under, and the factory's project file requires: success means the
// commit's change runs live or, with a description starting held:, that the
// roller does not block the commit while no roll may start; its runs alone
// decide its chain verdict. Failure means it will not run live, pending
// means a roll task is carrying it or, with held:, that the open roll is cut
// before it and its later runs carry the change.
const RollStatusContext = "factory/roll"

func RollNames(changes map[string]string) []string {
	var names []string
	for _, t := range RollTargets {
		if _, ok := changes[t.Name]; ok {
			names = append(names, t.Name)
		}
	}
	return names
}

// RollCommit writes a roll task's one commit onto the branch on the bot's
// fork. The roll ships its cut: the commit of the task's newest run that
// holds main's files, whose code passed main's tests. The branch is cut
// there, so its pull request checks that code, its diff is only the pins and
// it merges though main has moved on, and it pins the cut's own build: each
// digest of the cut's request, which lists every image whose build differs
// from main's pin, and FACTORY_COMMIT the cut. The requests of the cut and of
// the older runs, its ancestors, are the commits the roll carries: they are
// marked with the write and settle with the roll. A newer run's request,
// whose commit the cut lacks, is taken back (takeBack). A write to a branch
// that exists (a newer run joined the roll) cuts it again and files its pull
// request fresh (refile), and so does a call with nothing to write when main
// changed the roll's files since the cut. A cut whose build is main's pins
// in every image has nothing to roll (nothingToRoll). When no run of the
// roll holds main's files, the roll ends (endMoved). With nothing to write
// and main's files unmoved it returns the branch head as it is. It is the
// roll's only work: no session, no sandbox, no model.
func (r *roll) RollCommit(ctx context.Context, taskID string) (string, error) {
	t, repo, err := r.Task(ctx, taskID)
	if err != nil {
		return "", err
	}
	if t.Source != kernel.SourceRoll {
		return "", activityio.TerminalError("task %s is no roll task (source %q)", t.ID, t.Source)
	}
	pending, err := r.store.UncommittedRolls(ctx, t.ID)
	if err != nil {
		return "", err
	}
	fork, branch := r.forgejo.Fork(repo), sessionfacts.TaskBranch(t)
	head, err := r.forgejo.BranchHeadSHA(ctx, fork.Owner, fork.Name, branch)
	exists := err == nil
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return "", err
	}
	if exists && head == t.SHA {
		// a cut that holds no commit yet: a run that died after cutting it
		exists = false
	}
	if exists {
		// every agent task's token writes the fork, this branch included
		written, err := r.store.RollHead(ctx, t.ID)
		if err != nil {
			return "", err
		}
		if head != written && written != "" {
			// an empty commit on the written one, the re-fire of the
			// checks (RerunChecks) or a human's, holds what it wrote
			if empty, err := r.emptyOn(ctx, fork, head, written); err != nil {
				return "", err
			} else if empty {
				written = head
			}
		}
		if head != written {
			// the branch at a head the store itself wrote for this task
			// (an earlier commit of the roll, not the newest) is
			// factoryd's own: the markings past it are not on the branch,
			// and the write below cuts the branch again with them — a
			// concurrent RollCommit whose write this call read the branch
			// before and the store after
			recorded, err := r.store.RebaseRolls(ctx, t.ID, head)
			if err != nil {
				return "", err
			}
			if !recorded {
				// a run that died between its write and its record finds
				// its own commit: the one it writes on the task's base for
				// the cut, the request of the commit the base's run stands
				// for, which carries the cut's and the older runs' requests
				reqs, err := r.store.TaskRolls(ctx, t.ID)
				if err != nil {
					return "", err
				}
				tested, err := r.forgejo.TestedCommit(ctx, repo, t.SHA)
				if err != nil {
					return "", err
				}
				i, own := slices.IndexFunc(reqs, func(q RollRequest) bool { return q.SHA == tested }), false
				if i >= 0 {
					if own, err = r.ownCommit(ctx, fork, head, t.SHA, reqs[i]); err != nil {
						return "", err
					}
				}
				if !own {
					return "", activityio.TerminalError("the roll's branch %s is at %s, not at %s, the commit factoryd wrote: a roll adopts only the commit it writes on its cut",
						branch, head, cmp.Or(written, "(none recorded)"))
				}
				adopted := rollSHAs(reqs[:i+1])
				if err := r.store.MarkRollsCommitted(ctx, t.ID, adopted, head); err != nil {
					return "", err
				}
				r.record(ctx, t.ID, "roll_commit", map[string]any{"commit": head, "rolls": adopted, "adopted": true})
				return head, nil
			}
			// the rebase freed requests the branch lacks; the write
			// reads the branch as it is now and marks at the head it
			// writes, never at the one it read first
			if head, err = r.forgejo.BranchHeadSHA(ctx, fork.Owner, fork.Name, branch); err != nil {
				return "", err
			}
			if pending, err = r.store.UncommittedRolls(ctx, t.ID); err != nil {
				return "", err
			}
		}
	}
	if len(pending) == 0 {
		if !exists {
			return "", activityio.TerminalError("roll task %s has no roll request to commit", t.ID)
		}
		moved, err := r.pinsMoved(ctx, repo, t.SHA)
		if err != nil || !moved {
			return head, err
		}
	}
	if !exists {
		if err := r.forgejo.EnsureFork(ctx, repo); err != nil {
			return "", err
		}
	}
	if err := r.forgejo.SyncFork(ctx, fork); err != nil {
		return "", err
	}
	reqs, err := r.store.TaskRolls(ctx, t.ID)
	if err != nil {
		return "", err
	}
	if exists && t.PRNumber == 0 {
		return "", activityio.TerminalError("the roll's branch %s is open with no pull request to cut again", branch)
	}
	at, cut, carried, dropped, err := r.rollCut(ctx, repo, reqs)
	if err != nil {
		return "", err
	}
	if at == "" {
		return "", r.endMoved(ctx, repo, t, reqs)
	}
	why := fmt.Sprintf("main's files changed since this commit, so the roll is cut at %s, before it: the next run that holds main's files rolls its change", textutil.ShortSHA(cut.SHA))
	// pending: a success would end the cards of the older commits the open
	// roll carries, its run being newer than theirs
	if err := r.takeBack(ctx, repo, t, dropped, "pending", why); err != nil {
		return "", err
	}
	if len(cut.Changes) == 0 {
		return "", r.nothingToRoll(ctx, repo, t, cut, carried, head)
	}
	if exists && at == t.SHA && !slices.ContainsFunc(carried, func(q RollRequest) bool { return !q.Committed }) {
		return head, nil // the branch is the cut's write already
	}
	reqs = carried
	// the workflow-directory guard compares the branch with its base
	if err := r.store.SetTaskSHA(ctx, t.ID, at); err != nil {
		return "", err
	}
	if t.PRNumber != 0 {
		return r.refile(ctx, t, repo, fork, branch, at, cut, reqs)
	}
	changes, err := r.rollEdits(ctx, fork, at, cut)
	if err != nil {
		return "", err
	}
	if err := r.forgejo.DeleteBranch(ctx, fork.Owner, fork.Name, branch); err != nil {
		return "", err
	}
	if err := r.forgejo.CreateBranchAt(ctx, fork, branch, at); err != nil {
		return "", err
	}
	commit, err := r.forgejo.CommitFiles(ctx, fork.Owner, fork.Name, branch, "", forge.Attribution{Role: "roll", Task: t.ID, Human: t.Author},
		rollMessage(cut), changes)
	if err != nil {
		return "", err
	}
	if err := r.store.MarkRollsCommitted(ctx, t.ID, rollSHAs(reqs), commit); err != nil {
		return "", err
	}
	r.record(ctx, t.ID, "roll_commit", map[string]any{"commit": commit, "rolls": rollSHAs(reqs), "files": len(changes)})
	return commit, nil
}

// rollFileNames are the files a roll edits, once each.
func rollFileNames() []string {
	var names []string
	for _, t := range RollTargets {
		if !slices.Contains(names, t.File) {
			names = append(names, t.File)
		}
	}
	return names
}

// movedFiles lists the files a roll edits whose content at ref differs from
// mains, main's head's. A roll's branch cut at ref merges only when it lists none:
// the cut is then the merge base, and main changed none of the lines the
// roll edits or lies next to. A file that ref lacks counts as differing.
func movedFiles(ctx context.Context, f *forge.Forgejo, repo kernel.Repo, ref string, mains map[string][]byte) ([]string, error) {
	var moved []string
	for _, name := range rollFileNames() {
		theirs, err := f.FileAt(ctx, repo.Owner, repo.Name, ref, name)
		if errors.Is(err, kernel.ErrNotFound) || err == nil && !bytes.Equal(mains[name], theirs) {
			moved = append(moved, name)
		} else if err != nil {
			return nil, err
		}
	}
	return moved, nil
}

// MainHead is main's head as a roll reads it: the commit, the commit its
// main CI run stands for (TestedCommit), and the files a roll edits.
type MainHead struct {
	sha, tested string
	files       map[string][]byte
}

// ReadMain reads main's head as a roll reads it.
func ReadMain(ctx context.Context, f *forge.Forgejo, repo kernel.Repo) (MainHead, error) {
	sha, err := f.BranchHeadSHA(ctx, repo.Owner, repo.Name, kernel.MainBranch)
	if err != nil {
		return MainHead{}, err
	}
	tested, err := f.TestedCommit(ctx, repo, sha)
	if err != nil {
		return MainHead{}, err
	}
	files := map[string][]byte{}
	for _, name := range rollFileNames() {
		content, err := f.FileAt(ctx, repo.Owner, repo.Name, kernel.MainBranch, name)
		if err != nil {
			return MainHead{}, err
		}
		files[name] = content
	}
	return MainHead{sha: sha, tested: tested, files: files}, nil
}

// RollBase is the commit a roll of sha's build is cut at, so that its pull
// request merges and its diff is only the roll's pins: main's head when sha
// is the commit main's run stands for, main having moved past sha only
// under k8s/; sha itself when it holds main's roll files; "" with the files
// main changed since sha otherwise.
func RollBase(ctx context.Context, f *forge.Forgejo, repo kernel.Repo, sha string, m MainHead) (string, []string, error) {
	if sha == m.tested {
		return m.sha, nil, nil
	}
	moved, err := movedFiles(ctx, f, repo, sha, m.files)
	if err != nil || len(moved) > 0 {
		return "", moved, err
	}
	return sha, nil, nil
}

// MovedWhy names each moved file with the newest commit on main that
// changed it, as far as Forgejo answers.
func MovedWhy(ctx context.Context, f *forge.Forgejo, repo kernel.Repo, files []string) string {
	var parts []string
	for _, name := range files {
		sha, subject, err := f.LatestCommitSubject(ctx, repo.Owner, repo.Name, kernel.MainBranch, name)
		if err != nil {
			parts = append(parts, name)
			continue
		}
		parts = append(parts, fmt.Sprintf("%s (%s %s)", name, textutil.ShortSHA(sha), subject))
	}
	return strings.Join(parts, ", ")
}

// pinsMoved reads whether main changed a file a roll edits since the commit
// its branch is cut at.
func (r *roll) pinsMoved(ctx context.Context, repo kernel.Repo, cut string) (bool, error) {
	m, err := ReadMain(ctx, r.forgejo, repo)
	if err != nil {
		return false, err
	}
	moved, err := movedFiles(ctx, r.forgejo, repo, cut, m.files)
	return len(moved) > 0, err
}

// rollCut is the request of the task's newest run that has a commit to be
// cut at (RollBase), and that commit, at: there the branch is cut, so that
// its pull request merges and its diff is only the roll's pins. carried are
// the requests the cut carries, its own and the older runs', oldest first:
// on main a run's commit descends from every older run's. dropped are the
// newer runs' requests, whose commits the cut lacks. No request has a
// commit to be cut at: at is "".
func (r *roll) rollCut(ctx context.Context, repo kernel.Repo, reqs []RollRequest) (at string, cut RollRequest, carried, dropped []RollRequest, err error) {
	m, err := ReadMain(ctx, r.forgejo, repo)
	if err != nil {
		return "", RollRequest{}, nil, nil, err
	}
	sorted := slices.SortedFunc(slices.Values(reqs), func(a, b RollRequest) int { return cmp.Compare(a.RunID, b.RunID) })
	for i := len(sorted) - 1; i >= 0; i-- {
		at, _, err := RollBase(ctx, r.forgejo, repo, sorted[i].SHA, m)
		if err != nil {
			return "", RollRequest{}, nil, nil, err
		}
		if at != "" {
			return at, sorted[i], sorted[:i+1], sorted[i+1:], nil
		}
	}
	return "", RollRequest{}, nil, nil, nil
}

// takeBack gives back requests no roll carries, a newer run's at a cut (its
// commit is judged again once main's head moves) or every request of a roll
// that ends (endMoved), and reports each commit held in state: pending at a
// cut, where the open roll's later runs carry the change, success at an end,
// so no pending verdict stays. It goes through ForgetRollRequest: a first
// attempt's request goes and its commit is unjudged again, a retry's goes
// back to the failed attempt it overwrote, which keeps its place on the
// ladder and stays seen.
func (r *roll) takeBack(ctx context.Context, repo kernel.Repo, t kernel.Task, reqs []RollRequest, state, why string) error {
	for _, req := range reqs {
		if err := r.forgejo.CreateCommitStatus(ctx, repo.Owner, repo.Name, req.SHA,
			forge.CommitStatus{State: state, Context: RollStatusContext, Description: textutil.Truncate("held: "+why, 200)}); err != nil {
			log.Printf("roll task %s: %s: report held: %v", t.ID, req.SHA, err)
		}
		if err := r.store.ForgetRollRequest(ctx, req.SHA); err != nil {
			return err
		}
	}
	return nil
}

// endMoved ends a roll whose files main has changed past, a hand roll or a
// card having merged while it was open: none of its runs holds main's
// files. Its requests are taken back (takeBack), so the next run that holds
// main's files rolls and the end counts no failed attempt.
func (r *roll) endMoved(ctx context.Context, repo kernel.Repo, t kernel.Task, reqs []RollRequest) error {
	m, err := ReadMain(ctx, r.forgejo, repo)
	if err != nil {
		return err
	}
	moved, err := movedFiles(ctx, r.forgejo, repo, t.SHA, m.files)
	if err != nil {
		return err
	}
	why := fmt.Sprintf("main changed %s since %s: the next run that holds it rolls", MovedWhy(ctx, r.forgejo, repo, moved), textutil.ShortSHA(t.SHA))
	if err := r.takeBack(ctx, repo, t, reqs, "success", why); err != nil {
		return err
	}
	return activityio.TerminalError("%s", why)
}

// nothingToRoll ends a roll whose cut's build is main's pins in every image:
// no roll changes FACTORY_COMMIT alone. It closes the roll's pull request
// and marks the requests the cut carries with the roll, so they settle live
// when the task ends done (versionRollNothing), and answers nothing to roll.
func (r *roll) nothingToRoll(ctx context.Context, repo kernel.Repo, t kernel.Task, cut RollRequest, carried []RollRequest, head string) error {
	why := fmt.Sprintf("nothing to roll: the images of %s are main's pins, every one", textutil.ShortSHA(cut.SHA))
	if t.PRNumber != 0 {
		if err := r.closeRollPull(ctx, repo, t, why); err != nil {
			return err
		}
	}
	if err := r.store.MarkRollsCommitted(ctx, t.ID, rollSHAs(carried), head); err != nil {
		return err
	}
	r.record(ctx, t.ID, "roll_commit", map[string]any{"rolls": rollSHAs(carried), "nothing": true})
	return nothingToRollError("%s", why)
}

// closeRollPull closes roll t's pull request, while it is open, with why as
// its last comment, and cancels the checks of one closed unmerged.
func (r *roll) closeRollPull(ctx context.Context, repo kernel.Repo, t kernel.Task, why string) error {
	st, err := r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, t.PRNumber)
	if err != nil || st.Merged {
		return err
	}
	if st.State == "open" {
		if _, err := r.forgejo.CreateIssueComment(ctx, repo.Owner, repo.Name, t.PRNumber, "Closing this roll: "+why); err != nil {
			return err
		}
		if err := r.forgejo.ClosePullRequest(ctx, repo.Owner, repo.Name, t.PRNumber); err != nil {
			return err
		}
	}
	r.stopClosedPullRequest(ctx, repo, t.ID, st)
	return nil
}

// refile answers a roll whose cut moves, a newer run having joined it or
// main having changed its files past the old cut, by cutting its branch
// again at the new cut: the superseded pull request closes with a note, the
// branch is deleted and cut there with one commit of the cut's build
// (rollEdits), and a fresh pull request, titled and described by the cut's
// summary, is filed for it, which the roll card names. reqs, the requests
// the cut carries, are marked with the commit. It returns the fresh branch
// head.
func (r *roll) refile(ctx context.Context, t kernel.Task, repo, fork kernel.Repo, branch, at string, cut RollRequest, reqs []RollRequest) (string, error) {
	changes, err := r.rollEdits(ctx, fork, at, cut)
	if err != nil {
		return "", err
	}
	if err := r.closeRollPull(ctx, repo, t, "a newer run joined this roll, so a fresh pull request is filed from a branch cut at "+at); err != nil {
		return "", err
	}
	if err := r.forgejo.DeleteBranch(ctx, fork.Owner, fork.Name, branch); err != nil {
		return "", err
	}
	if err := r.forgejo.CreateBranchAt(ctx, fork, branch, at); err != nil {
		return "", err
	}
	commit, err := r.forgejo.CommitFiles(ctx, fork.Owner, fork.Name, branch, "", forge.Attribution{Role: "roll", Task: t.ID, Human: t.Author},
		rollMessage(cut), changes)
	if err != nil {
		return "", err
	}
	summary := r.untrusted(t, cut.Summary)
	body := fmt.Sprintf("%s\n\nCloses #%d\n\nOpened by the factory for card #%d.", summary, t.IssueNumber, t.IssueNumber)
	fresh, err := r.forgejo.CreatePullRequest(ctx, repo.Owner, repo.Name, fork.Owner+":"+branch, kernel.MainBranch, textutil.FirstLine(summary), body)
	if err != nil {
		return "", err
	}
	if err := r.store.SetTaskPR(ctx, t.ID, fresh.Number); err != nil {
		return "", err
	}
	card := fmt.Sprintf("A newer run joined this roll and its branch is cut again at %s. Pull request #%d is superseded by #%d: %s",
		at, t.PRNumber, fresh.Number, fresh.URL)
	if _, err := r.forgejo.CreateIssueComment(ctx, repo.Owner, repo.Name, t.IssueNumber, card); err != nil {
		log.Printf("roller: task %s: name the fresh pull request on the card: %v", t.ID, err)
	}
	if err := r.store.MarkRollsCommitted(ctx, t.ID, rollSHAs(reqs), commit); err != nil {
		return "", err
	}
	r.record(ctx, t.ID, "roll_commit", map[string]any{"commit": commit, "rolls": rollSHAs(reqs), "files": len(changes), "refiled": true, "pr": fresh.Number})
	return commit, nil
}

// rollMessage is the subject of the commit a roll writes: the summary's
// first line alone. The summary lists the subjects of the commits the roll
// carries, and Forgejo starts no run for a head whose message holds a skip
// string such as an interim push's "[skip ci]"; the pull request's body
// keeps the whole summary.
func rollMessage(cut RollRequest) string { return textutil.FirstLine(cut.Summary) }

func rollSHAs(reqs []RollRequest) []string {
	var out []string
	for _, req := range reqs {
		out = append(out, req.SHA)
	}
	return out
}

// rollEdits are the file changes that bring the roll's files at commit at
// on fork, where the branch is cut, to cut's own build: each digest its
// request names, and FACTORY_COMMIT the cut, the commit the pinned images
// come from. Only the files whose content changes, in rollFileNames' order.
func (r *roll) rollEdits(ctx context.Context, fork kernel.Repo, at string, cut RollRequest) ([]forge.FileChange, error) {
	var changes []forge.FileChange
	for _, path := range rollFileNames() {
		was, blob, err := r.forgejo.FileContent(ctx, fork.Owner, fork.Name, at, path)
		if err != nil {
			return nil, err
		}
		content := was
		for _, name := range RollNames(cut.Changes) {
			if target, _ := rollTarget(name); target.File == path {
				if content, err = bumpDigest(content, target.Image, cut.Changes[name]); err != nil {
					return nil, activityio.TerminalError("%s: %v", path, err)
				}
			}
		}
		if path == "k8s/factoryd.yaml" {
			if content, err = setCommit(content, cut.SHA); err != nil {
				return nil, activityio.TerminalError("%s: %v", path, err)
			}
		}
		if !bytes.Equal(content, was) {
			changes = append(changes, forge.FileChange{Path: path, Content: content, Blob: blob})
		}
	}
	return changes, nil
}

// emptyOn reports whether head is a commit that changes no file and whose
// one parent is base.
func (r *roll) emptyOn(ctx context.Context, fork kernel.Repo, head, base string) (bool, error) {
	parents, err := r.forgejo.CommitParents(ctx, fork.Owner, fork.Name, head)
	if err != nil || !slices.Equal(parents, []string{base}) {
		return false, err
	}
	files, err := r.forgejo.CommitChangedFiles(ctx, fork.Owner, fork.Name, head)
	return len(files) == 0, err
}

// ownCommit reports whether head is the commit RollCommit writes for cut on
// commit at, which a run that died between its write and its record left
// unrecorded: its one parent is at, it changes the roll's files only, and
// they hold exactly what rollEdits makes of them. Nothing else on the
// branch is factoryd's: a roll takes no queue turn, so no sync merges main
// into it.
func (r *roll) ownCommit(ctx context.Context, fork kernel.Repo, head, at string, cut RollRequest) (bool, error) {
	parents, err := r.forgejo.CommitParents(ctx, fork.Owner, fork.Name, head)
	if err != nil || !slices.Equal(parents, []string{at}) {
		return false, err
	}
	changes, err := r.rollEdits(ctx, fork, at, cut)
	if err != nil {
		return false, err
	}
	diff, err := r.forgejo.CommitChangedFiles(ctx, fork.Owner, fork.Name, head)
	if err != nil {
		return false, err
	}
	want := map[string][]byte{}
	for _, c := range changes {
		want[c.Path] = c.Content
	}
	for _, path := range diff {
		if _, ok := want[path]; !ok {
			return false, nil
		}
	}
	for path, content := range want {
		got, _, err := r.forgejo.FileContent(ctx, fork.Owner, fork.Name, head, path)
		if err != nil || !bytes.Equal(got, content) {
			return false, err
		}
	}
	return true, nil
}

// AwaitRollout is a roll's last wait: after its merge it
// waits until the merge's rollout is confirmed — for every roll target
// whose pinned reference the merge changed, read on the merge commit
// against its first parent as the roll watcher judges it, its
// Deployment carries the reference and is available after Flux applied
// it — or the bound passes, when it answers Confirmed: false. A
// transient error keeps the wait; a factoryd that stops has the next
// one take the wait over from its heartbeat.
func (r *roll) AwaitRollout(ctx context.Context, taskID string, pr int64, bound time.Duration) (cases.RolloutResult, error) {
	_, repo, err := r.Task(ctx, taskID)
	if err != nil {
		return cases.RolloutResult{}, err
	}
	until := time.Now().Add(bound)
	for {
		confirmed, names, err := r.rolloutConfirmed(ctx, repo, pr)
		if err != nil {
			if !time.Now().Before(until) {
				return cases.RolloutResult{}, err
			}
			log.Printf("roll %s: rollout: %v", taskID, err)
		} else if confirmed {
			slices.Sort(names)
			return cases.RolloutResult{Confirmed: true, Live: names}, nil
		}
		now := time.Now()
		if !now.Before(until) {
			return cases.RolloutResult{}, nil
		}
		activity.RecordHeartbeat(ctx)
		if err := Pause(ctx, min(RollPoll, until.Sub(now))); err != nil {
			return cases.RolloutResult{}, err
		}
	}
}

// rolloutConfirmed reads whether pull request pr's merge is rolled out
// on the factory's own Deployments: confirmed once every roll target
// whose pinned reference the merge changed — its file on the merge
// commit against the merge's first parent — is carried by its
// Deployment and is available after Flux applied it. names are the
// Deployments that went live; a merge Forgejo has not answered yet is
// simply not confirmed yet.
func (r *roll) rolloutConfirmed(ctx context.Context, repo kernel.Repo, pr int64) (confirmed bool, names []string, err error) {
	state, err := r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, pr)
	if err != nil {
		return false, nil, err
	}
	if !state.Merged || state.MergeCommit == "" {
		return false, nil, nil
	}
	parents, err := r.forgejo.CommitParents(ctx, repo.Owner, repo.Name, state.MergeCommit)
	if err != nil {
		return false, nil, err
	}
	if len(parents) == 0 {
		return false, nil, fmt.Errorf("merge %s of pull request %d has no parent", state.MergeCommit, pr)
	}
	pending := map[string][]RollChange{}
	for _, t := range RollTargets {
		now, err := r.rollRefAt(ctx, repo, state.MergeCommit, t)
		if err != nil {
			return false, nil, err
		}
		before, err := r.rollRefAt(ctx, repo, parents[0], t)
		if err != nil {
			return false, nil, err
		}
		if before != now {
			pending[t.Deployment] = append(pending[t.Deployment], RollChange{Target: t, Ref: now})
		}
	}
	live, err := LiveDeployments(ctx, r.kube, r.cfg.FactoryNamespace, pending)
	if err != nil {
		return false, nil, err
	}
	return len(live) == len(pending), live, nil
}

// LiveDeployments are the Deployments of pending that run every reference
// the merge changed and are available after Flux applied it, each read in
// the namespace of its target: the factory's own unless the target names
// another.
func LiveDeployments(ctx context.Context, kube DeploymentReader, namespace string, pending map[string][]RollChange) ([]string, error) {
	live := []string{}
	for dep, changes := range pending {
		d, err := kube.Deployment(ctx, changes[0].Target.DeploymentNamespace(namespace), dep)
		if err != nil {
			return nil, err
		}
		ready := true
		for _, c := range changes {
			ready = ready && d.Carries(c.Ref)
		}
		applied, ok := d.Applied()
		if !ok {
			return nil, fmt.Errorf("deployment %s has no kustomize-controller entry", dep)
		}
		liveAt, ok := d.Live()
		if ready && ok && !liveAt.Before(applied) {
			live = append(live, dep)
		}
	}
	return live, nil
}

// rollRefAt is a roll target's pinned reference in its file at ref.
func (r *roll) rollRefAt(ctx context.Context, repo kernel.Repo, ref string, t RollTarget) (string, error) {
	raw, err := r.forgejo.FileAt(ctx, repo.Owner, repo.Name, ref, t.File)
	if err != nil {
		return "", err
	}
	pinned, _, err := PinnedRef(raw, t.Image)
	if err != nil {
		return "", fmt.Errorf("%s at %s: %w", t.File, ref, err)
	}
	return pinned, nil
}

func nothingToRollError(format string, args ...any) error {
	return temporal.NewNonRetryableApplicationError(fmt.Sprintf(format, args...), activityio.ErrNothingToRoll, nil)
}
