package projects

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

const (
	// githubStates is how often at most the pass reads the open GitHub
	// pull requests' states.
	githubStates = 5 * time.Minute
	// githubPassTime bounds a pass, which runs in the registrar's loop.
	githubPassTime = 4 * time.Minute
	// githubSyncTime bounds a GitHubSync, which runs beside the loop.
	githubSyncTime = 5 * time.Minute
	// githubCapKiB is the largest project repository, in Forgejo's KiB,
	// that git fetches for GitHub.
	githubCapKiB = 200 << 10
)

// githubPass takes each card of an export of mode pull_requests that
// merged since the export was put to GitHub, oldest first; at most every
// githubStates it reads the state of each open GitHub pull request, one
// call each, and drops each export's finished sync branches. The export's state counts the open ones. A card's refusal is
// its state, which no pass retries; an error is logged and the next pass
// tries again.
func (r *Registrar) githubPass(ctx context.Context) {
	if r.GitHub == nil || r.Mirrors == nil {
		return
	}
	refresh := time.Since(r.githubAt) >= githubStates
	if refresh {
		r.githubAt = time.Now()
	}
	ctx, cancel := context.WithTimeout(ctx, githubPassTime)
	defer cancel()
	ps, err := r.Store.Projects(ctx)
	if err != nil {
		log.Printf("projects: github pull requests: %v", err)
		return
	}
	for _, p := range ps {
		m, ok, err := r.Mirrors.MirrorToken(ctx, p.Name, factoryd.MirrorExport)
		if err == nil && !ok {
			continue
		}
		if err == nil && refresh {
			err = r.dropSyncBranches(ctx, p)
		}
		if err == nil && m.Mode == factoryd.ModePullRequests {
			err = r.githubPulls(ctx, p, m, refresh)
		}
		if err != nil {
			log.Printf("project %s: github pull requests: %v", p.Name, err)
		}
	}
}

// dropSyncBranches deletes the github/sync-* branches of p's fork whose
// pull request is no longer open, unless a git operation runs: a sync's
// push and pull request come under the same lock.
func (r *Registrar) dropSyncBranches(ctx context.Context, p kernel.Project) error {
	if !r.gitMu.TryLock() {
		return nil
	}
	defer r.gitMu.Unlock()
	repo := p.Repo()
	fork := r.Forgejo.Fork(repo)
	branches, err := forge.GetPages[struct{ Name string }](ctx, r.Forgejo.Call, "/api/v1/repos/"+fork.String()+"/branches?")
	if errors.Is(err, kernel.ErrNotFound) {
		return nil
	}
	var open []forge.WirePR
	if err == nil {
		open, err = forge.GetPages[forge.WirePR](ctx, r.Forgejo.Call, "/api/v1/repos/"+repo.String()+"/pulls?state=open&")
	}
	for _, b := range branches {
		if err == nil && strings.HasPrefix(b.Name, "github/sync-") && !slices.ContainsFunc(open, func(pr forge.WirePR) bool {
			return pr.Head.Ref == b.Name && pr.Head.Repo.FullName == fork.String()
		}) {
			err = r.Forgejo.DeleteBranch(ctx, fork.Owner, fork.Name, b.Name)
		}
	}
	return err
}

func (r *Registrar) githubPulls(ctx context.Context, p kernel.Project, m factoryd.Mirror, refresh bool) error {
	cards, err := r.Mirrors.GitHubCards(ctx, p.Repository, m.Since)
	if err != nil {
		return err
	}
	open := 0
	for _, t := range cards {
		n, url, state := t.GitHubPR, t.GitHubPRURL, t.GitHubPRState
		var cerr error
		switch {
		case state == "":
			n, url, state, cerr = r.exportCard(ctx, p, m, t)
		case refresh:
			state, cerr = r.GitHub.PullState(ctx, m.Token, m.Remote, n)
		}
		switch {
		case cerr != nil:
			err, state = errors.Join(err, fmt.Errorf("card %s: %w", t.ID, cerr)), t.GitHubPRState
		case state != t.GitHubPRState:
			err = errors.Join(err, r.Mirrors.SetGitHubPR(ctx, t.ID, n, url, state))
		}
		if state == "open" {
			open++
		}
	}
	words := fmt.Sprintf("%d open pull requests", open)
	if open == 1 {
		words = "1 open pull request"
	}
	err = errors.Join(err, r.Mirrors.SetMirrorState(ctx, p.Name, factoryd.MirrorExport, words, "", time.Now()))
	if err != nil {
		return errors.New(strings.ReplaceAll(err.Error(), m.Token, "[token]"))
	}
	return nil
}

// exportCard pushes card t's head as merged, Forgejo's refs/pull/<n>/head,
// to m's GitHub repository as the card's branch and opens a pull request
// of it there, unless another git operation runs. A definite refusal (a
// GitHub 4xx, from the first read of the repository on, a project
// repository over githubCapKiB, a push GitHub refuses)
// answers the card's failed state; any other failure is an error the next
// pass retries.
func (r *Registrar) exportCard(ctx context.Context, p kernel.Project, m factoryd.Mirror, t kernel.Task) (int64, string, string, error) {
	if !r.gitMu.TryLock() {
		return 0, "", "", errors.New("another git operation runs")
	}
	defer r.gitMu.Unlock()
	gh, err := r.GitHub.Repo(ctx, m.Token, m.Remote)
	if refused := (*forge.GitHubError)(nil); errors.As(err, &refused) && refused.Status < 500 {
		return 0, "", fmt.Sprintf("failed: GitHub refused the export's repository %s: %v", m.Remote, err), nil
	}
	if err != nil {
		return 0, "", "", err
	}
	if over, err := r.overCap(ctx, p, "to take a card to GitHub"); over != "" || err != nil {
		return 0, "", over, err
	}
	dir, err := forge.BareRepo(ctx)
	defer os.RemoveAll(dir) // #nosec G104 -- a temporary directory
	branch := sessionfacts.TaskBranch(t)
	if err == nil {
		_, err = forge.Git(ctx, dir, forge.BasicLogin(r.ProjectsUser, r.Forgejo.ProjectsToken), "fetch", "-q",
			r.GitHub.Forgejo+"/"+p.Repository+".git", fmt.Sprintf("refs/pull/%d/head:refs/heads/%s", t.PRNumber, branch))
	}
	if err == nil {
		_, err = forge.Git(ctx, dir, forge.BasicLogin(m.Username, m.Token), "push", "-q", r.GitHub.Git+"/"+m.Remote+".git", "refs/heads/"+branch)
		if msg := fmt.Sprint(err); err != nil && (strings.Contains(msg, "returned error: 4") || strings.Contains(msg, "rejected")) {
			return 0, "", "failed: the push of " + branch + " to GitHub was refused: " + strings.ReplaceAll(msg, m.Token, "[token]"), nil
		}
	}
	if err != nil {
		return 0, "", "", err
	}
	body := fmt.Sprintf("%s\n\nMerged in the AI software factory as %s/%s/pulls/%d (task %s).",
		t.Objective, r.Forgejo.PublicURL, p.Repository, t.PRNumber, t.ID)
	n, url, err := r.GitHub.OpenPull(ctx, m.Token, m.Remote, branch, gh.DefaultBranch, textutil.FirstLine(t.Objective), body)
	var refused *forge.GitHubError
	switch {
	case errors.As(err, &refused) && refused.Status == http.StatusForbidden && strings.HasPrefix(refused.Message, "Resource not accessible"):
		return 0, "", "failed: " + branch + ` is on GitHub, but the export's token may not open pull requests: it needs the permission "Pull requests: read and write"`, nil
	case errors.As(err, &refused) && refused.Status < 500:
		return 0, "", "failed: GitHub refused the pull request: " + refused.Error(), nil
	case err != nil:
		return 0, "", "", err
	}
	return n, url, "open", nil
}

// overCap answers, for project p's repository over githubCapKiB, the
// plain line refusing to fetch it for why.
func (r *Registrar) overCap(ctx context.Context, p kernel.Project, why string) (string, error) {
	kib, err := r.Forgejo.ProjectRepoSize(ctx, p.Repo())
	if err != nil || kib <= githubCapKiB {
		return "", err
	}
	return fmt.Sprintf("failed: %s is %d MiB, over the %d MiB the factory fetches %s", p.Repository, kib>>10, githubCapKiB>>10, why), nil
}

// ErrNoExport is a project without a GitHub export.
var ErrNoExport = errors.New("the project has no GitHub export")

// GitHubSync brings project name's GitHub default branch back when it
// moved since the last sync and main lacks it: pushed to the bot's fork as
// github/sync-<short sha> with a pull request to main as the bot, so its
// CI runs as a fork's, without the repository's secrets, and an approver
// merges it like any other. A head that changes .forgejo/, .gitea/ or
// .github/ is refused, as a card's is, and so is one
// main shares no history with. It answers what it did, which the export
// row keeps as its last sync, or why it failed, which the row keeps too.
func (r *Registrar) GitHubSync(ctx context.Context, name, by string) (string, error) {
	r.gitMu.Lock()
	defer r.gitMu.Unlock()
	run, cancel := context.WithTimeout(ctx, githubSyncTime)
	defer cancel()
	m, ok, err := r.Mirrors.MirrorToken(run, name, factoryd.MirrorExport)
	if err != nil || !ok {
		return "", cmp.Or(err, ErrNoExport)
	}
	sha, note, err := r.githubSync(run, name, m, by)
	result := note
	if err != nil {
		err = errors.New(strings.ReplaceAll(err.Error(), m.Token, "[token]"))
		sha, result = m.Synced, "failed: "+err.Error()
	}
	write, done := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer done()
	return note, errors.Join(err, r.Mirrors.SetMirrorSynced(write, name, sha, result))
}

func (r *Registrar) githubSync(ctx context.Context, name string, m factoryd.Mirror, by string) (sha, note string, err error) {
	p, ok, err := r.Store.Project(ctx, name)
	if err != nil || !ok {
		return "", "", cmp.Or(err, ErrNoExport)
	}
	if over, err := r.overCap(ctx, p, "to sync from GitHub"); over != "" || err != nil {
		return "", "", cmp.Or(err, errors.New(strings.TrimPrefix(over, "failed: ")))
	}
	gh, err := r.GitHub.Repo(ctx, m.Token, m.Remote)
	switch {
	case err != nil:
		return "", "", err
	case gh.KiB > githubCapKiB:
		return "", "", fmt.Errorf("%s is %d MiB on GitHub, over the %d MiB the factory fetches to sync from GitHub", m.Remote, gh.KiB>>10, githubCapKiB>>10)
	}
	dir, err := forge.BareRepo(ctx)
	defer os.RemoveAll(dir) // #nosec G104 -- a temporary directory
	if err == nil {
		_, err = forge.Git(ctx, dir, forge.BasicLogin(m.Username, m.Token), "fetch", "-q", r.GitHub.Git+"/"+m.Remote+".git", "HEAD:refs/heads/github")
	}
	if err == nil {
		sha, err = forge.Git(ctx, dir, "", "rev-parse", "refs/heads/github")
	}
	if err == nil && sha != m.Synced {
		_, err = forge.Git(ctx, dir, forge.BasicLogin(r.ProjectsUser, r.Forgejo.ProjectsToken), "fetch", "-q", r.GitHub.Forgejo+"/"+p.Repository+".git",
			kernel.MainBranch+":refs/heads/"+kernel.MainBranch)
	}
	if err != nil {
		return "", "", err
	}
	short, of := textutil.ShortSHA(sha), "GitHub's default branch of "+m.Remote
	if sha == m.Synced {
		return sha, of + " is still at " + short + ", which the last sync brought back: nothing to sync.", nil
	}
	base, err := forge.Git(ctx, dir, "", "merge-base", "refs/heads/"+kernel.MainBranch, "refs/heads/github")
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		return "", "", fmt.Errorf("%s at %s shares no history with main: nothing synced", of, short)
	case err != nil:
		return "", "", err
	case base == sha:
		return sha, "main holds " + of + " at " + short + ": nothing to sync.", nil
	}
	if _, err := forge.Git(ctx, dir, "", "diff", "--quiet", base, "refs/heads/github", "--", ".forgejo", ".gitea", ".github"); err != nil {
		return "", "", fmt.Errorf("%s at %s changes .forgejo/, .gitea/ or .github/, which no pull request of the factory's may change: bring it back by hand", of, short)
	}
	repo, branch := p.Repo(), "github/sync-"+short
	fork := r.Forgejo.Fork(repo)
	if err := r.Forgejo.EnsureFork(ctx, repo); err != nil {
		return "", "", err
	}
	if _, err := forge.Git(ctx, dir, forge.BasicLogin(r.Forgejo.BotUser, r.Forgejo.BotPassword), "push", "-q", r.GitHub.Forgejo+"/"+fork.String()+".git",
		"refs/heads/github:refs/heads/"+branch); err != nil {
		return "", "", err
	}
	pr, err := r.Forgejo.CreatePullRequest(ctx, repo.Owner, repo.Name, fork.Owner+":"+branch, kernel.MainBranch, "Sync from GitHub "+short,
		fmt.Sprintf("%s at %s, brought back for %s.", of, sha, by))
	if err != nil {
		return "", "", err
	}
	// The pull request stands on the bot's fork: its card is filed there,
	// where the workflow reads and merges it (roadmap 187).
	r.fileSyncCard(ctx, p, fork, pr.Number, sha, by)
	return sha, fmt.Sprintf("Pull request #%d brings %s at %s to main: %s", pr.Number, of, short, pr.URL), nil
}

// GitHubSyncCard is the brief of the card of sync pull request pr, which
// brings the default branch of repository's GitHub remote at sha back for
// by.
func GitHubSyncCard(repository, sha, by string, pr int64) brief.Text {
	b := cases.SourceBriefs[kernel.SourceGitHubSync](cases.BriefFacts{Name: repository})
	b.Body = fmt.Sprintf("%s's default branch at %s, brought back for %s as pull request #%d. Merging this card merges that pull request.",
		repository, sha, by, pr)
	return b
}

// fileSyncCard files the card of the sync pull request pr (roadmap 187):
// an issue of its own through FileFactoryPRTask, authored by requester by,
// whose merge merges that pull request, so the chat, the board and the
// merge rule cover it as they cover every card. A failure is logged, not
// returned: the pull request stands open either way, and the next sync of
// a newer SHA opens another card. Idempotent by repository and pull request,
// so a sync whose pull request already has a card files none.
func (r *Registrar) fileSyncCard(ctx context.Context, p kernel.Project, fork kernel.Repo, pr int64, sha, by string) {
	if r.Tasks == nil || pr == 0 {
		return
	}
	if _, ok, err := r.Tasks.TaskByPR(ctx, p.Repo().String(), pr); err != nil {
		log.Printf("project %s: the card of the sync pull request %d: %v", p.Name, pr, err)
		return
	} else if ok {
		return // this pull request's card exists: nothing to file
	}
	sum := sha256.Sum256([]byte("sync " + p.Repository + " " + strconv.FormatInt(pr, 10)))
	id := "t-" + hex.EncodeToString(sum[:6])
	if r.Workflows == nil {
		return
	}
	b := GitHubSyncCard(p.Repository, sha, by, pr)
	if _, ref, err := factoryd.FileFactoryPRTask(ctx, r.Tasks, r.Forgejo, r.Workflows, r.Timeline, r.Policy().Document.Budget, p, b, nil,
		kernel.Task{ID: id, Kind: "agent", Objective: alerts.IssueObjective(b.Title, b.Body), Author: by, Source: kernel.SourceGitHubSync}, pr, ""); err != nil {
		log.Printf("project %s: the card of the sync pull request %d: %v", p.Name, pr, err)
	} else {
		log.Printf("project %s: sync pull request %d filed as issue #%d", p.Name, pr, ref.Number)
	}
}
