package upkeep

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/follow"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// The facts of a failure card's ask: factFollowPart names the part, which
// the card's Try again reads, and factFollowHeld says the repository and
// the cluster hold the old versions, so nothing waits for a human's look.
const (
	factFollowPart = "follow_part"
	factFollowHeld = "follow_held"
)

// FollowFailedQuestion is the failure card of a move: the part and its
// versions, what failed with its text, whether the return held, and what
// the part's maker or the project says about it. Try again opens a new pull
// request for the same versions, and End the card leaves the target tried.
// A card whose move left the old versions in place closes by itself once
// its target is gone (followTargetGone).
func FollowFailedQuestion(in factoryd.FollowMoveInput, f FollowFailure) cases.HumanQuestion {
	var ret string
	switch {
	case !f.Merged:
		ret = "The pull request did not merge, so nothing was returned."
	case f.Returned.Held:
		ret = fmt.Sprintf("The factory returned the move: pull request #%d reverted the merge %s, and its checks and Flux's statuses are success. The repository and the cluster say the old versions again.", f.Returned.PR, textutil.ShortSHA(f.Commit))
	case f.Returned.Why != "":
		ret = fmt.Sprintf("The factory could not return the move: %s.", strings.TrimSuffix(f.Returned.Why, "."))
		if f.Returned.PR != 0 {
			ret += fmt.Sprintf(" Pull request #%d, the revert, stands.", f.Returned.PR)
		}
		ret += " The cluster may still run the new versions: look at it first."
	default:
		ret = fmt.Sprintf("The move merged as %s, and the factory did not return it: the judgment itself did not run. Look at the cluster, and revert the merge by hand if it needs it.", textutil.ShortSHA(f.Commit))
	}
	info := fmt.Sprintf("The follow routine moved part %s (lane %s) in pull request #%d: %s.\n\nThe move failed: %s\n\n%s",
		in.Part, in.Lane, in.PR, strings.Join(in.Moves, "; "), f.Why, ret)
	if in.After != "" {
		info += "\n\nAbout this part: " + strings.TrimSpace(in.After)
	}
	if in.Notes != "" {
		info += "\n\nThe maker's release notes: " + in.Notes
	}
	info += "\n\nTry the move again opens a new pull request for the same versions and runs it as before. End the card leaves the part as it is: this target stays tried, and the next version of the lists makes a new target."
	waits := "The follow routine's moves of part " + in.Part + " wait for this card."
	if !f.Held() {
		waits = "The follow routine's runs wait for this card: the cluster may still run the move."
		info += " The routine's runs wait until this card is answered, so that no other move joins this one in the cluster."
	} else {
		info += " Part " + in.Part + " waits until this card is answered, or until the lists carry another version of it: the card then closes by itself. The routine moves the other parts meanwhile."
	}
	b := cases.SourceBriefs[kernel.SourceFollowFailed](cases.BriefFacts{Name: in.Part})
	return cases.HumanQuestion{
		Ask:      b.Title,
		Why:      b.Why,
		Info:     info,
		Choices:  cases.Choices(cases.ActRetry+"/"+cases.VariantFollow, cases.ActClose),
		Happened: fmt.Sprintf("Part %s did not move: %s.", in.Part, strings.TrimSuffix(strings.Join(in.Moves, "; "), ".")),
		Waits:    waits,
		Source:   "the follow routine",
	}
}

// FollowFail files the failure card of a move that failed, and closes its pull
// request when it stands open: a head that failed its checks, or one a human
// never merged, is no one's to merge any more. The one card of the part
// stands: a second failure while one is open files none.
func (r *Jobs) FollowFail(ctx context.Context, in factoryd.FollowMoveInput, f FollowFailure) error {
	p, ok, err := r.Routines.Project(ctx, in.Project)
	if err != nil || !ok {
		return errors.Join(err, activityio.TerminalError("move %s: no project %s in the store", in.Part, in.Project))
	}
	repo := p.Repo()
	if !f.Merged {
		if pr, err := r.Forgejo.PullRequestState(ctx, repo.Owner, repo.Name, in.PR); err == nil && pr.State == "open" {
			if err := r.Forgejo.ClosePullRequest(ctx, repo.Owner, repo.Name, in.PR); err != nil {
				return err
			}
		}
	}
	if _, standing, err := r.Follow.Cards.StandingQuestion(ctx, p.Repository, followCardMarker(in.Part)); err != nil || standing {
		return err
	}
	card, err := factoryd.EscalateToHumanWith(ctx, r.Store, r.Forgejo, repo, FollowFailedQuestion(in, f), "the follow routine", kernel.Task{Source: kernel.SourceFollowFailed},
		map[string]any{factFollowPart: in.Part, factFollowHeld: f.Held()})
	if err != nil {
		return err
	}
	r.followStep(ctx, repo, in, "failed: "+f.Why)
	r.followStep(ctx, repo, in, "filed the failure card "+cases.ShownName(card)+".")
	return nil
}

// followTargetGone closes part's failure card card, whose move left the
// old versions in place, once nothing is left to try again: the part is not
// behind the lists of tree any more, or the lists carry another version, a
// target that has no attempt yet. It reports the close, after which the
// part moves again.
func (r *Jobs) followTargetGone(ctx context.Context, p kernel.Project, tree mainTree, card kernel.Task, part string) (bool, error) {
	why := "Part " + part + " is not behind the lists any more"
	if i := slices.IndexFunc(tree.results, func(res follow.Result) bool { return res.Part.Name == part }); i >= 0 && tree.results[i].Behind() > 0 {
		repo := p.Repo()
		pr, err := r.Forgejo.FindPullRequestByHead(ctx, repo.Owner, repo.Name, kernel.MainBranch, r.Forgejo.Fork(repo), followBranch(part, tree.results[i].Changes, 1))
		if err != nil || pr != nil {
			return false, err
		}
		why = "The lists carry another version of part " + part + ", which the routine's next run moves"
	}
	msg := why + ", so there is nothing left to try again. Closing this issue."
	if err := r.Timeline.WithdrawAsk(ctx, card, msg, nil); err != nil {
		return false, err
	}
	return true, factoryd.CloseIssueAsFactory(ctx, r.Store, r.Forgejo, card, msg)
}

// FollowReturn takes a merged move back: the revert of its merge commit goes
// to a pull request of the bot, which is checked and merged as the move's
// was, and Flux's statuses on the revert must be success. Held says the
// repository and the cluster have the old versions again.
func (r *Jobs) FollowReturn(ctx context.Context, in factoryd.FollowMoveInput, landed FollowLanded) (FollowReturned, error) {
	repo, err := r.followRepo(ctx, in)
	if err != nil {
		return FollowReturned{}, err
	}
	title := "Return the follow routine's move of part " + in.Part
	body := fmt.Sprintf("The judgment of the follow routine's move of part %s (pull request #%d) failed, so this pull request reverts its merge %s.", in.Part, in.PR, textutil.ShortSHA(landed.Commit))
	state, why, err := factoryd.LandRevert(ctx, r.Forgejo, r.Forgejo, r.Store, repo, landed.Commit, "factory/follow-return-"+textutil.ShortSHA(landed.Commit), title, body, "follow", func(number int64) {
		r.followStep(ctx, repo, in, fmt.Sprintf("the judgment failed: pull request #%d reverts the merge.", number))
	})
	if err != nil {
		return FollowReturned{}, err
	}
	if why != "" {
		return FollowReturned{PR: state.Number, Why: why}, nil
	}
	if why, err := r.followChain(ctx, repo, FollowLanded{Commit: state.MergeCommit, At: time.Now()}); err != nil || why != "" {
		return FollowReturned{PR: state.Number, Why: "the revert merged as " + textutil.ShortSHA(state.MergeCommit) + ", and " + why}, err
	}
	r.followStep(ctx, repo, in, "the return held: the chain is green on "+textutil.ShortSHA(state.MergeCommit)+".")
	return FollowReturned{PR: state.Number, Held: true}, nil
}

// RetryFollow is the failure card's Try again, the work of its answer: a
// new attempt at the card's part, for the versions the lists carry now. The
// attempt rule lets it through by a counter on the branch: the first free
// one of the target. A move in flight, or a part that is not behind any
// more, answers a refusal that names it. The card closes once the new pull
// request opens.
func (r *Jobs) RetryFollow(ctx context.Context, t kernel.Task) error {
	if r.Follow == nil {
		return errors.New("this factoryd runs no follow routine")
	}
	v := r.Policy()
	name, cfg, ok := v.ProjectOf(t.Repository)
	if !ok {
		return fmt.Errorf("no project has the repository %s", t.Repository)
	}
	i := slices.IndexFunc(cfg.Routines, func(rt policy.Routine) bool { return rt.Pass == policy.PassFollow })
	if i < 0 {
		return fmt.Errorf("project %s has no follow routine", name)
	}
	c, err := r.Store.NewestAskCase(ctx, t.ID)
	if err != nil {
		return err
	}
	part, _ := c.Facts[factFollowPart].(string)
	if part == "" {
		return fmt.Errorf("the card names no part")
	}
	p, ok, err := r.Routines.Project(ctx, name)
	if err != nil || !ok {
		return errors.Join(err, fmt.Errorf("no project %s in the store", name))
	}
	defer r.followLock(p)()
	flight, _, err := r.followMoves(ctx, p)
	if err != nil {
		return err
	}
	if flight != nil {
		return fmt.Errorf("the move of part %s runs, pull request #%d: wait for it", flight.Part, flight.PR)
	}
	tree, err := r.followBehind(ctx, p)
	if err != nil {
		return err
	}
	for _, res := range tree.results {
		if res.Part.Name != part || res.Behind() == 0 {
			continue
		}
		if line, err := r.storeLacks(ctx, tree, res); err != nil {
			return err
		} else if line != "" {
			return errors.New(line)
		}
		repo, fork := p.Repo(), r.Forgejo.Fork(p.Repo())
		attempt := 1
		for ; ; attempt++ {
			pr, err := r.Forgejo.FindPullRequestByHead(ctx, repo.Owner, repo.Name, kernel.MainBranch, fork, followBranch(part, res.Changes, attempt))
			if err != nil {
				return err
			}
			if pr == nil {
				break
			}
		}
		if _, err := r.startMove(ctx, p, cfg.Routines[i], 0, res, followBranch(part, res.Changes, attempt), nil); err != nil {
			return err
		}
		return factoryd.CloseIssueAsFactory(ctx, r.Store, r.Forgejo, t,
			"A human pressed “Try the move again”: attempt "+fmt.Sprint(attempt)+" of part "+part+" opened its pull request. This issue closes.")
	}
	return factoryd.CloseIssueAsFactory(ctx, r.Store, r.Forgejo, t, "A human pressed “Try the move again”, and part "+part+" is not behind the lists any more: there is nothing to try. This issue closes.")
}
