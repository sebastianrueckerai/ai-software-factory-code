package factoryd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The template pass (roadmap 165) brings a template's later changes to the
// projects seeded from it as one pull request, TemplateUpdateTitle, from
// TemplateUpdateBranch on factory-projects' fork of the repository: from a
// fork, its jobs hold a read-only token like every other pull request's.
// Since roadmap 187 the pull request is a card: openTemplateUpdate
// files it with FileFactoryPRTask, so the chat, the board and the merge rule
// cover it; the card's merge merges the pull request, its close closes it.
const (
	TemplateUpdateBranch = "factory/template-update"
	TemplateUpdateTitle  = "Template update"
)

// TemplateUpdates runs the template pass on every ready factory project
// with a template, one log line each, and counts the cards it filed: the
// run of policy.yaml's template-pass routine (roadmap 267). A project's
// failure is its log line, a failed read of the projects the pass's. One
// pass runs at a time.
func (r *Registrar) TemplateUpdates(ctx context.Context) (cards int, err error) {
	r.templateMu.Lock()
	defer r.templateMu.Unlock()
	r.templateCards = 0
	ps, err := r.Store.Projects(ctx)
	if err != nil {
		return 0, err
	}
	for _, p := range ps {
		if !p.File || p.Objects != policy.ObjectsFactory || p.ReadyAt.IsZero() || p.Template == "" {
			continue
		}
		c, err := r.templateUpdate(ctx, p)
		if err != nil {
			log.Printf("project %s: template update: %v", p.Name, err)
			continue
		}
		log.Printf("project %s: template update: %s", p.Name, c)
	}
	return r.templateCards, nil
}

// templateUpdate renders p's template as the seed does and compares main's
// .forgejo/ files with it. The files of factory/, the factory's own part of
// a project such as factory/update.yaml, and deploy/smoke.sh, which the card
// that owns deploy/ fills, come only when main lacks them: the project owns
// them after. Its whole deploy/ comes when main has none and the project
// registers staging. It keeps the pull request to the files that differ:
// opened, brought to them, or closed when none does.
func (r *Registrar) templateUpdate(ctx context.Context, p kernel.Project) (kube.Change, error) {
	if p.TemplateFiles == nil {
		return "", fmt.Errorf("template %q is not in the configuration version in force", p.Template)
	}
	rendered, err := r.renderTemplate(p)
	if err != nil {
		return "", err
	}
	f, repo := r.Forgejo.As(r.ProjectsUser, r.Forgejo.ProjectsToken), p.Repo()
	deployed, err := f.ProjectFileExists(ctx, repo, "main", "deploy")
	if err != nil {
		return "", err
	}
	want, why := map[string][]byte{}, map[string]string{}
	for path, content := range rendered {
		if !deployed && strings.HasPrefix(path, "deploy/") {
			want[path], why[path] = content, "deploy/ missing"
			continue
		}
		factorys := strings.HasPrefix(path, ".forgejo/")
		if !factorys && !strings.HasPrefix(path, "factory/") && path != "deploy/smoke.sh" {
			continue
		}
		have, _, err := f.FileContent(ctx, repo.Owner, repo.Name, "main", path)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			want[path], why[path] = content, "missing"
		case err != nil:
			return "", err
		case factorys && !bytes.Equal(have, content):
			want[path], why[path] = content, "differs"
		}
	}
	pr, err := f.FindOpenPullRequestForBranch(ctx, repo.Owner, repo.Name, f.Fork(repo), TemplateUpdateBranch)
	switch {
	case err != nil:
		return "", err
	case len(want) == 0 && pr == nil:
		return kube.Unchanged, nil
	case len(want) == 0:
		return r.closeTemplateUpdate(ctx, f, repo, pr.Number, "main's files equal the template's")
	case pr == nil:
		return r.openTemplateUpdate(ctx, p, want, templateUpdateBody(p.Template, why))
	}
	return r.keepTemplateUpdate(ctx, f, p, *pr, want, templateUpdateBody(p.Template, why))
}

// openTemplateUpdate runs the template pass's opening branch of project p:
// it cuts the branch from main on the fork, made and synced first, with
// want, opens the pull request and files its card (roadmap 187). A branch
// a closed pull request left goes to leftBranch instead. The new pull
// request replaces the one closed last: a card that one was due (cardDue)
// closes as factoryd's, its issue naming the new card.
func (r *Registrar) openTemplateUpdate(ctx context.Context, p kernel.Project, want map[string][]byte, body string) (kube.Change, error) {
	f, repo := r.Forgejo.As(r.ProjectsUser, r.Forgejo.ProjectsToken), p.Repo()
	fork := f.Fork(repo)
	_, err := f.BranchHeadSHA(ctx, fork.Owner, fork.Name, TemplateUpdateBranch)
	if err == nil {
		return r.leftBranch(ctx, f, p, want)
	}
	if !errors.Is(err, kernel.ErrNotFound) {
		return "", err
	}
	last, err := f.LastClosedPullRequestFrom(ctx, repo.Owner, repo.Name, f.BotUser, fork, TemplateUpdateBranch)
	if err != nil {
		return "", err
	}
	var replaced *kernel.Task
	if last != nil && !last.Merged {
		if replaced, _, err = r.cardDue(ctx, repo, last.Number); err != nil {
			return "", err
		}
	}
	if err := f.EnsureFork(ctx, repo); err != nil {
		return "", err
	}
	if err := f.SyncFork(ctx, fork); err != nil {
		return "", err
	}
	changes, err := fileChanges(ctx, f, fork, "main", want, nil)
	if err != nil {
		return "", err
	}
	if _, err := f.CommitFiles(ctx, fork.Owner, fork.Name, "main", TemplateUpdateBranch, forge.Attribution{Role: "registration"}, "Template update from "+p.Template+" (registration)", changes); err != nil {
		return "", err
	}
	ref, err := f.CreatePullRequest(ctx, repo.Owner, repo.Name, fork.Owner+":"+TemplateUpdateBranch, "main", TemplateUpdateTitle, body)
	if err != nil {
		// a branch without its pull request would read as the last one closed
		return "", errors.Join(err, f.DeleteBranch(ctx, fork.Owner, fork.Name, TemplateUpdateBranch))
	}
	card, _, err := r.fileTemplateCard(ctx, p, ref.Number, strings.Join(slices.Sorted(maps.Keys(want)), ", "))
	if err != nil {
		return "", err
	}
	if replaced != nil {
		if err := CloseIssueAsFactory(ctx, r.Cards, r.Forgejo, *replaced, fmt.Sprintf("Pull request #%d replaces #%d. Its card is %s.", ref.Number, last.Number, ShownName(card))); err != nil {
			return "", err
		}
	}
	return kube.Change(fmt.Sprintf("created pull request #%d: %s", ref.Number, strings.Join(slices.Sorted(maps.Keys(want)), ", "))), nil
}

// TemplateUpdateCard is the brief of the card of template update pull
// request number of template, which changes files.
func TemplateUpdateCard(template string, number int64, files string) BriefText {
	b := SourceBriefs[kernel.SourceTemplateUpdate](BriefFacts{Name: template})
	b.Body = "factoryd opened pull request #" + strconv.FormatInt(number, 10) + " (" + TemplateUpdateTitle + ") for template " + template +
		": it brings the template's later changes to this project. Its files: " + files + ". The card's merge merges the pull request.\n"
	return b
}

// fileTemplateCard files the card of the template update pull request
// number on project p (roadmap 187): source template-update, so its run
// verifies the open pull request instead of opening one. Without a card
// store it files none. The pass counts the cards filed.
func (r *Registrar) fileTemplateCard(ctx context.Context, p kernel.Project, number int64, files string) (kernel.Task, forge.IssueRef, error) {
	if r.Cards == nil {
		return kernel.Task{}, forge.IssueRef{}, nil
	}
	t, ref, err := FileFactoryPRTask(ctx, r.Cards, r.Forgejo, r.Workflows, r.Timeline, r.Policy().Document.Budget, p, TemplateUpdateCard(p.Template, number, files), []string{"improvement"},
		kernel.Task{ID: kernel.NewTaskID(), Source: kernel.SourceTemplateUpdate}, number, "")
	if err == nil {
		r.templateCards++
	}
	return t, ref, err
}

// cardByPR is the newest card the template update pull request number on
// repo has, if any; a Registrar without a card store has none, and the
// pass behaves as before roadmap 187.
func (r *Registrar) cardByPR(ctx context.Context, repo kernel.Repo, number int64) (kernel.Task, bool, error) {
	if r.Cards == nil {
		return kernel.Task{}, false, nil
	}
	cards, err := r.Cards.TasksByPR(ctx, repo.String(), number)
	if err != nil || len(cards) == 0 {
		return kernel.Task{}, false, err
	}
	return cards[0], true, nil
}

// cardDue reports why the template update pull request number on repo is
// due a card, "" when it is not. It is due one when it has none (it came
// before roadmap 187), and one more when its newest card failed by
// factoryd's own doing, no verdict on the pull request; failed is that
// card. Either the policy gate refused it as forbidden to agents (the
// final reason on its timeline), as it refused a factory pull request's
// card before such a pull request was no agent's change, and the card
// filed for it is never refused so. Or it is the pull request's one card
// and failed before any gate judged it (finding 224): a second card that
// fails leaves it be, so the pass files again once per pull request.
// Without a card store no card is due.
func (r *Registrar) cardDue(ctx context.Context, repo kernel.Repo, number int64) (failed *kernel.Task, why string, err error) {
	if r.Cards == nil {
		return nil, "", nil
	}
	cards, err := r.Cards.TasksByPR(ctx, repo.String(), number)
	switch {
	case err != nil:
		return nil, "", err
	case len(cards) == 0:
		return nil, "it has no card", nil
	case cards[0].Status != "failed":
		return nil, "", nil
	}
	tl, err := r.Timeline.Objects.Get(ctx, "sessions/"+cards[0].ID+"/timeline.jsonl")
	if err != nil {
		return nil, "", err
	}
	if reason, _ := lastStep(tl, "final")["reason"].(string); strings.Contains(reason, refusedToAgents) {
		return &cards[0], "was refused as forbidden to agents, which a factory pull request is not", nil
	}
	if len(cards) > 1 {
		return nil, "", nil
	}
	judged, err := r.Cards.ReachedReview(ctx, cards[0].ID)
	if err != nil || judged {
		return nil, "", err
	}
	return &cards[0], "failed before any gate judged it", nil
}

// refusedToAgents is in the reason of a card the policy gate refused as an
// agent's change to a class forbidden to agents.
const refusedToAgents = " is forbidden to agents: "

// fileDueCard files the card pull request number is due (cardDue). The
// failed card it replaces closes as factoryd's recorded close, its comment
// naming the card filed again.
func (r *Registrar) fileDueCard(ctx context.Context, p kernel.Project, number int64, failed *kernel.Task, want map[string][]byte) error {
	card, _, err := r.fileTemplateCard(ctx, p, number, strings.Join(slices.Sorted(maps.Keys(want)), ", "))
	if err != nil || failed == nil {
		return err
	}
	return CloseIssueAsFactory(ctx, r.Cards, r.Forgejo, *failed, fmt.Sprintf("Filed again as %s.", ShownName(card)))
}

// leftBranch keeps the branch a closed pull request left when a person
// closed it unmerged and it still holds want: the close stands
// until the render changes. A close by its card's failure of factoryd's
// own doing (cardDue) is no person's: the pass reopens the pull request, as
// the bot that closed it, and files its card again. Otherwise it
// deletes the branch, and the next pass opens the new pull request: Forgejo
// closes a deleted branch's pull requests in the background, which could
// take a new one with them.
func (r *Registrar) leftBranch(ctx context.Context, f *forge.Forgejo, p kernel.Project, want map[string][]byte) (kube.Change, error) {
	repo, fork := p.Repo(), f.Fork(p.Repo())
	last, err := f.LastClosedPullRequestFrom(ctx, repo.Owner, repo.Name, f.BotUser, fork, TemplateUpdateBranch)
	if err != nil {
		return "", err
	}
	if last != nil && !last.Merged {
		changes, err := fileChanges(ctx, f, fork, TemplateUpdateBranch, want, nil)
		if err != nil {
			return "", err
		}
		if len(changes) == 0 {
			failed, why, err := r.cardDue(ctx, repo, last.Number)
			if err != nil {
				return "", err
			}
			if failed == nil {
				return kube.Change(fmt.Sprintf("waiting: #%d closed unmerged; the template's next change reopens it", last.Number)), nil
			}
			if err := r.Forgejo.ReopenPullRequest(ctx, repo.Owner, repo.Name, last.Number); err != nil {
				return "", err
			}
			if err := r.fileDueCard(ctx, p, last.Number, failed, want); err != nil {
				return "", err
			}
			return kube.Change(fmt.Sprintf("reopened pull request #%d: card %s %s, filed again", last.Number, failed.ID, why)), nil
		}
	}
	return kube.Change("waiting: deleted the branch " + fork.String() + ":" + TemplateUpdateBranch + " a closed pull request left; the next pass opens a new one"),
		f.DeleteBranch(ctx, fork.Owner, fork.Name, TemplateUpdateBranch)
}

// keepTemplateUpdate brings the open pull request's branch to want, and
// its description to body. Main is merged in first when the branch needs
// changes or Forgejo finds it not mergeable (Forgejo merges nothing into a
// branch up to date); a main that conflicts with the branch closes the
// pull request, which the next pass opens anew from main.
func (r *Registrar) keepTemplateUpdate(ctx context.Context, f *forge.Forgejo, p kernel.Project, pr forge.PullRequestRef, want map[string][]byte, body string) (kube.Change, error) {
	repo, fork := p.Repo(), f.Fork(p.Repo())
	changes, err := branchChanges(ctx, f, repo, pr.Number, want)
	if err != nil {
		return "", err
	}
	c := kube.Unchanged
	if len(changes) > 0 || !pr.Mergeable {
		err := f.UpdatePullRequest(ctx, repo.Owner, repo.Name, pr.Number)
		if errors.Is(err, forge.ErrUpdateConflict) {
			return r.closeTemplateUpdate(ctx, f, repo, pr.Number, "main conflicts with its branch, and the next pass opens it anew from main")
		}
		if err == nil {
			changes, err = branchChanges(ctx, f, repo, pr.Number, want)
		}
		if err == nil && len(changes) > 0 {
			_, err = f.CommitFiles(ctx, fork.Owner, fork.Name, TemplateUpdateBranch, "", forge.Attribution{Role: "registration"}, "Template update from "+p.Template+" (registration)", changes)
		}
		if err != nil {
			return "", err
		}
		paths := []string{}
		for _, ch := range changes {
			paths = append(paths, ch.Path)
		}
		if len(paths) == 0 {
			paths = append(paths, "main merged in")
		}
		c = kube.Change(fmt.Sprintf("updated pull request #%d: %s", pr.Number, strings.Join(paths, ", ")))
	}
	if pr.Body != body {
		if err := f.EditPullRequestBody(ctx, repo.Owner, repo.Name, pr.Number, body); err != nil {
			return "", err
		}
		if c == kube.Unchanged {
			c = kube.Change(fmt.Sprintf("updated pull request #%d: its description", pr.Number))
		}
	}
	if failed, why, err := r.cardDue(ctx, repo, pr.Number); err != nil {
		return "", err
	} else if why != "" {
		if err := r.fileDueCard(ctx, p, pr.Number, failed, want); err != nil {
			return "", err
		}
	}
	return c, nil
}

// branchChanges bring the pull request's branch to want, and every other
// file it changes back to main's, so its diff carries nothing else.
func branchChanges(ctx context.Context, f *forge.Forgejo, repo kernel.Repo, number int64, want map[string][]byte) ([]forge.FileChange, error) {
	files, err := f.PullRequestFiles(ctx, repo.Owner, repo.Name, number)
	if err != nil {
		return nil, err
	}
	target, gone := maps.Clone(want), []string{}
	for _, file := range files {
		path := file.Filename
		if _, ok := target[path]; ok {
			continue
		}
		content, _, err := f.FileContent(ctx, repo.Owner, repo.Name, "main", path)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			gone = append(gone, path)
		case err != nil:
			return nil, err
		default:
			target[path] = content
		}
	}
	return fileChanges(ctx, f, f.Fork(repo), TemplateUpdateBranch, target, gone)
}

// fileChanges are the changes that bring ref of repo to files and delete
// the paths of gone it has.
func fileChanges(ctx context.Context, f *forge.Forgejo, repo kernel.Repo, ref string, files map[string][]byte, gone []string) ([]forge.FileChange, error) {
	var out []forge.FileChange
	for _, path := range slices.Concat(slices.Sorted(maps.Keys(files)), gone) {
		have, blob, err := f.FileContent(ctx, repo.Owner, repo.Name, ref, path)
		if err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return nil, err
		}
		content, keep := files[path]
		switch {
		case !keep && blob != "":
			out = append(out, forge.FileChange{Path: path, Blob: blob, Delete: true})
		case keep && (blob == "" || !bytes.Equal(have, content)):
			out = append(out, forge.FileChange{Path: path, Content: content, Blob: blob})
		}
	}
	return out, nil
}

// closeTemplateUpdate says why in a comment by the bot (factory-projects'
// token has no issue scope), then deletes pull request number's branch, so
// none outlives a close of factoryd's own (leftBranch), and closes it,
// which Forgejo also does for a deleted branch. The comment comes first:
// once the branch is gone the pull request reads as closed and a comment
// that failed is not made again. A call after a failed delete or close
// finds the comment and posts no second one. It closes the card's issue
// before all of these when one exists, as factoryd's recorded close with
// why as its comment (roadmap 187): the close ends the card as an
// approver's would.
func (r *Registrar) closeTemplateUpdate(ctx context.Context, f *forge.Forgejo, repo kernel.Repo, number int64, why string) (kube.Change, error) {
	fork := f.Fork(repo)
	if task, ok, err := r.cardByPR(ctx, repo, number); err != nil {
		return "", err
	} else if ok {
		if err := CloseIssueAsFactory(ctx, r.Cards, r.Forgejo, task, fmt.Sprintf("Closing pull request #%d: %s. This card ends with it.", number, why)); err != nil {
			return "", fmt.Errorf("close card %s: %w", task.ID, err)
		}
	}
	if err := r.Forgejo.CommentOnce(ctx, repo.Owner, repo.Name, number, "Closing this pull request: "+why+"."); err != nil {
		return "", err
	}
	if err := f.DeleteBranch(ctx, fork.Owner, fork.Name, TemplateUpdateBranch); err != nil {
		return "", err
	}
	if err := f.ClosePullRequest(ctx, repo.Owner, repo.Name, number); err != nil {
		return "", err
	}
	return kube.Change(fmt.Sprintf("closed pull request #%d: %s", number, why)), nil
}

// templateUpdateBody lists each file the pull request writes and why.
func templateUpdateBody(template string, why map[string]string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Template %s, rendered for this project as registration seeds it, differs from main in these files:\n\n", template)
	for _, path := range slices.Sorted(maps.Keys(why)) {
		fmt.Fprintf(&b, "- `%s`: %s\n", path, why[path])
	}
	b.WriteString("\nfactoryd keeps this pull request to the template every hour and closes it once main equals it. It is a card: factoryd filed one for it, whose gates an approver's approval passes and whose merge merges this pull request.\n")
	return b.String()
}
