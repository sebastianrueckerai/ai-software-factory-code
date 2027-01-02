package forge

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/retry"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// LandChecksBound is how long LandPullRequest waits for the checks of a
// head to leave pending, landChecksPoll how often it reads them, and
// landNoStatusGrace how long it waits for a head that has reported no
// status at all: a check that a pull request triggers reports a moment
// after the pull request opens.
var (
	LandChecksBound   = 20 * time.Minute
	landChecksPoll    = 15 * time.Second
	landNoStatusGrace = time.Minute
)

// AwayBound is how long a step outside a longer wait tries a Forgejo that is
// away.
const AwayBound = 6 * time.Minute

// awayError is a call that Forgejo did not answer.
type awayError struct{ error }

func (e awayError) Unwrap() error { return e.error }

// Away says that err is no answer of Forgejo to the request: no connection, a
// late or cut answer, or a status that passes, as while it restarts.
func Away(err error) bool { return errors.As(err, new(awayError)) }

// landSettle bounds the wait for a merge whose answer was lost to show on the
// pull request, once Forgejo refused to merge it again.
const landSettle = 2 * time.Minute

// UntilBack runs ask again while Forgejo is away, for AwayBound.
func UntilBack(ctx context.Context, ask func() error) error {
	return retry.Do(ctx, retry.Waits{By: time.Now().Add(AwayBound), First: time.Second, Most: landChecksPoll}, Away, ask)
}

// refusedError is a refusal of the factory's own: kube.ErrRefused in the
// factory's words, since Forgejo refused nothing.
type refusedError string

func (e refusedError) Error() string { return string(e) }

func (e refusedError) Is(target error) bool { return target == kube.ErrRefused }

// movedError is the refusal of a head that is not the checked one.
type movedError struct{ refusedError }

// HeadMoved says why pull request number with head now does not merge when the
// pass pushed want, "" when it is that head: a push after the checks ran would
// ride in with them.
func HeadMoved(number int64, now, want string) string {
	if now == want {
		return ""
	}
	return fmt.Sprintf("the head of pull request #%d is %s, and the pass pushed %s: a push since then is not checked", number, textutil.ShortSHA(now), textutil.ShortSHA(want))
}

// ownAccess is the tokens of repo's project. A store that does not answer is
// waited for as a Forgejo that is away.
func (f *Forgejo) ownAccess(ctx context.Context, repo kernel.Repo) (ProjectAccess, error) {
	p, _, err := f.Projects(ctx, repo.String())
	if err != nil {
		return ProjectAccess{}, awayError{fmt.Errorf("the project of %s: %w", repo, err)}
	}
	return f.Access(p), nil
}

// ApproveOwn approves pull request number of repo at head as the gate of its
// project: one that the factory made, or a human's that the console checked.
// Forgejo takes an approval of an older head, and counts it for the new one
// where main does not ignore stale approvals, so the head is read afterwards: a
// push from then on dismisses the approval.
func (f *Forgejo) ApproveOwn(ctx context.Context, repo kernel.Repo, number int64, head, body string) error {
	access, err := f.ownAccess(ctx, repo)
	switch {
	case err != nil:
		return err
	case access.Gate == "":
		return refusedError(fmt.Sprintf("the factory holds no gate token for %s: its project file names none, or its registration has not run", repo))
	}
	if err := f.ApprovePullRequest(ctx, access.Gate, repo.Owner, repo.Name, number, head, body); err != nil {
		return err
	}
	pr, err := f.PullRequestState(ctx, repo.Owner, repo.Name, number)
	if err != nil {
		return err
	}
	if why := HeadMoved(number, pr.HeadSHA, head); why != "" {
		return movedError{refusedError(why)}
	}
	return nil
}

// MergeOwn merges pull request number of repo, which ApproveOwn approved, at
// head as the merge account of its project.
func (f *Forgejo) MergeOwn(ctx context.Context, repo kernel.Repo, number int64, head string, a Attribution, subject string) error {
	access, err := f.ownAccess(ctx, repo)
	switch {
	case err != nil:
		return err
	case access.Merge == "":
		return refusedError(fmt.Sprintf("the factory holds no merge token for %s: its project file names none, or its registration has not run", repo))
	}
	return f.MergePullRequest(ctx, access.Merge, repo.Owner, repo.Name, number, head, a, subject)
}

// LandPullRequest approves and merges the factory's own pull request number
// of repo (ApproveOwn, MergeOwn) at the head it checked: Forgejo reports it
// mergeable (read again for up to MergeWaitBound), vet finds nothing to
// refuse, and no check of the head fails. Checks that are pending are waited
// for, up to LandChecksBound, and a Forgejo that is away, up to AwayBound. vet answers
// why a human must look at the pull request, "" when it passes; nil vets
// nothing. LandPullRequest answers why a human merges it, "" when no human
// needs to: it merged, or it closed.
func (f *Forgejo) LandPullRequest(ctx context.Context, repo kernel.Repo, number int64, a Attribution, subject string, vet func(PullRequestRef) string) string {
	var pr PullRequestRef
	read := func() (err error) {
		pr, err = f.PullRequestState(ctx, repo.Owner, repo.Name, number)
		return err
	}
	err := UntilBack(ctx, read)
	for waits := 0; err == nil && pr.State == "open" && !pr.Mergeable && waits < MaxMergeWaits; waits++ {
		select {
		case <-ctx.Done():
			err = ctx.Err()
		case <-time.After(MergeWaitBound / MaxMergeWaits):
			err = UntilBack(ctx, read)
		}
	}
	switch {
	case err != nil:
		return fmt.Sprintf("pull request #%d did not read: %v", number, err)
	case pr.State != "open":
		log.Printf("land %s: pull request #%d is no longer open (merged: %v)", repo, number, pr.Merged)
		return ""
	case !pr.Mergeable:
		return fmt.Sprintf("Forgejo still reported pull request #%d as not mergeable after %s", number, MergeWaitBound)
	}
	if vet != nil {
		if why := vet(pr); why != "" {
			return why
		}
	}
	if why := f.AwaitChecks(ctx, repo, pr.HeadSHA); why != "" {
		return why
	}
	// Forgejo copies a push to the fork into repo a moment later and answers
	// 500 to an approval until then
	err = UntilBack(ctx, func() error {
		return f.ApproveOwn(ctx, repo, number, pr.HeadSHA, "The factory's own change: "+subject)
	})
	switch {
	case errors.As(err, new(movedError)):
		return err.Error()
	case err != nil:
		return fmt.Sprintf("the gate's approval of pull request #%d failed: %v. Approve and merge it by hand", number, err)
	}
	head, lost := pr.HeadSHA, false // lost: a try with no answer may have merged, or still merges
	err = UntilBack(ctx, func() error {
		if lost {
			if err := read(); err != nil || pr.State != "open" {
				return err
			}
		}
		err := f.MergeOwn(ctx, repo, number, head, a, subject)
		lost = lost || Away(err)
		return err
	})
	if err != nil && lost {
		refused := err
		err = retry.Do(ctx, retry.Waits{By: time.Now().Add(landSettle), First: 5 * time.Second, Most: landChecksPoll}, func(error) bool { return true }, func() error {
			if read() == nil && pr.State != "open" {
				return nil
			}
			return refused
		})
	}
	if err != nil {
		return "the merge failed: " + err.Error()
	}
	log.Printf("land %s: merged pull request #%d at %s", repo, number, textutil.ShortSHA(pr.HeadSHA))
	return ""
}

// AwaitChecks reads the statuses of head until none is pending, and
// answers why they refuse the merge: one failed, one stayed pending past
// LandChecksBound, or they did not read: Forgejo refused the read, or was
// away until LandChecksBound. "" when none fails.
func (f *Forgejo) AwaitChecks(ctx context.Context, repo kernel.Repo, head string) string {
	start := time.Now()
	graceFrom := start // a Forgejo that was away starts the grace again
	var noChecks *bool // whether the repository has no pull request check, read once
	for {
		st, err := f.CombinedStatus(ctx, repo.Owner, repo.Name, head)
		if err != nil && (ctx.Err() != nil || !Away(err) || time.Since(start) >= LandChecksBound) {
			return fmt.Sprintf("the checks of its head %s did not read: %v", textutil.ShortSHA(head), err)
		}
		if err != nil {
			graceFrom = time.Now()
		}
		var pending *CommitStatus
		for i, s := range st.Statuses {
			switch s.State {
			case "failure", "error":
				return fmt.Sprintf("the check “%s” of its head %s has the state %s", s.Context, textutil.ShortSHA(head), s.State)
			case "pending":
				if pending == nil {
					pending = &st.Statuses[i]
				}
			}
		}
		waited, grace := time.Since(start), time.Since(graceFrom) < landNoStatusGrace
		if err == nil && len(st.Statuses) == 0 && grace {
			if noChecks == nil {
				none := !f.runsOnPullRequests(ctx, repo)
				noChecks = &none
			}
			if *noChecks {
				return ""
			}
		}
		switch {
		case pending != nil && waited >= LandChecksBound:
			return fmt.Sprintf("the check “%s” of its head %s has the state pending", pending.Context, textutil.ShortSHA(head))
		case err == nil && pending == nil && (len(st.Statuses) > 0 || !grace):
			return ""
		}
		select {
		case <-ctx.Done():
			return fmt.Sprintf("the checks of its head %s did not read: %v", textutil.ShortSHA(head), ctx.Err())
		case <-time.After(landChecksPoll):
		}
	}
}

// pullRequestTrigger finds a pull request trigger in a workflow file.
var pullRequestTrigger = regexp.MustCompile(`\bpull_request(_target)?\b`)

// runsOnPullRequests reports whether any workflow of repo's main, listed as
// the chain poller lists them, names a pull request trigger: only then does
// a head's status come a moment after its pull request opens. A list or a
// file that does not read says yes, so the grace stays.
func (f *Forgejo) runsOnPullRequests(ctx context.Context, repo kernel.Repo) bool {
	files, err := f.WorkflowList(ctx, repo)
	if err != nil {
		return true
	}
	for _, name := range files {
		body, err := f.FileAt(ctx, repo.Owner, repo.Name, kernel.MainBranch, name)
		if err != nil || pullRequestTrigger.Match(body) {
			return true
		}
	}
	return false
}

// MergeWaitBound is how long a merge refused with 405 "Please try again
// later" (Forgejo's check of the head still running) waits in all, in
// MaxMergeWaits sleeps, each followed by a read of the pull request. It
// is not yet sized from a measurement of production's check time: the
// value is a guess.
var MergeWaitBound = 10 * time.Second

// MaxMergeWaits is the number of those sleeps.
const MaxMergeWaits = 5
