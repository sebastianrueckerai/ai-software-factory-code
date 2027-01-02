package forge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// Forgejo mints and revokes the per-task git tokens (architecture 6.3,
// research Q3), authenticating as the bot user with basic auth — the live
// wire (Forgejo 15 / gitea 1.22): /users/{u}/tokens refuses token auth for
// minting ("auth method not allowed") and the /admin/users mint path does
// not exist. Each task gets a repo-scoped pair, deleted at task end:
// read:repository on the task's repository (the clone) and
// write:repository on the bot's fork (the branch push), so a leaked token
// can at most push the bot's own fork, for exactly one task.
type Forgejo struct {
	BaseURL     string // API calls: the in-cluster service
	PublicURL   string // links meant for people, e.g. https://git.aisoftwarefactory.world
	BotUser     string
	BotPassword string
	HTTP        *http.Client // nil = a mint-sized timeout

	// CIOrgToken is factory-ci's second token, read:organization only and
	// no repository (Forgejo refuses read:organization on a
	// repository-limited token): the trust gate reads the org's teams,
	// their repositories and members with it.
	CIOrgToken string
	// ProjectsToken is the dedicated user factory-projects' token,
	// write:repository on no fixed repository list: the owner
	// of every project organisation and no member of sf, so it reaches the
	// project repositories and nothing of the factory's own. It keeps a
	// project's webhook, collaborators, branch protection, deploy key,
	// Actions secrets and runners; the organisation and the repository
	// come from registration with the site admin's login from OpenBao.
	ProjectsToken string
	// Seeded are the tokens the seed makes, by their secret's name
	// (policy.SeedSecrets), which a seed project's file names:
	// forgejo-ci-registrar, factory-ci's write:repository on the code
	// repository (factory-ci sits in org sf's Owners team, which Forgejo's
	// runner API demands; main's whitelists exclude it); forgejo-merge, factory-merge's write:repository on the code
	// repository (main's merge whitelist holds it, its push
	// whitelist does not); forgejo-gate, factory-gate's write:repository on
	// the code repository (main's approvals whitelist holds it,
	// its merge and push whitelists do not); forgejo-chat, factory-chat's
	// write:repository and write:issue on the code and the infra
	// repository (a writer on neither's whitelists: the project agent's
	// turns no human started); forgejo-config, factory-config's
	// read:repository on the infra repository.
	Seeded map[string]string
	// token, when set, is the one call authenticates with instead of the
	// bot's login (As).
	token string
}

// As is f acting as user with token wherever it acts as the bot: its
// branch, file, fork and pull request calls, and Fork, are user's.
func (f *Forgejo) As(user, token string) *Forgejo {
	g := *f
	g.BotUser, g.BotPassword, g.token = user, "", token
	return &g
}

// ProjectAccess is what reaches a project's repository for what.
type ProjectAccess struct {
	// Read reads the collaborators and assignees (the trust gate) and the
	// webhooks where its user administers the repository.
	Read string
	// Actions lists the Actions jobs and registers runners.
	Actions string
	// Merge merges an approved pull request.
	Merge string
	// Gate approves, as the merge gate, a pull request the merge rule auto
	// merges.
	Gate string
	// Chat is the project agent's own identity, factory-chat, in every
	// turn no human started: it reads, comments, files and closes as a
	// writer on no whitelist.
	Chat string
}

// Access is the one mapping from a project to factoryd's tokens: a
// factory project's are registration's (its own factory-merge
// token reads and merges, its factory-gate token approves, its
// factory-chat token acts for the project agent, factory-projects owns its
// Actions), a seed project's are the seeded secrets its file names, never
// factory-projects'.
// An empty field is a token the project has none of.
func (f *Forgejo) Access(p kernel.Project) ProjectAccess {
	if p.Objects == policy.ObjectsFactory {
		return ProjectAccess{Read: p.MergeToken, Actions: f.ProjectsToken, Merge: p.MergeToken, Gate: p.GateToken, Chat: p.ChatToken}
	}
	return ProjectAccess{Read: f.Seeded[p.Tokens.Read], Actions: f.Seeded[p.Tokens.Actions], Merge: f.Seeded[p.Tokens.Merge],
		Gate: f.Seeded[p.Tokens.Gate], Chat: f.Seeded[p.Tokens.Chat]}
}

// Writers are the users the trust gate lets steer a task on p: a factory
// project's write collaborators (its organisation holds only
// factory-projects and its CI user in a team without code), a seed
// project's RepoWriters.
func (f *Forgejo) Writers(ctx context.Context, p kernel.Project) ([]string, error) {
	token := f.Access(p).Read
	if token == "" {
		return nil, fmt.Errorf("forgejo writers of %s: project %s has no read token", p.Repository, p.Name)
	}
	if p.Objects == policy.ObjectsFactory {
		writers, err := assignedCollaborators(ctx, f.TokenCall(token), p.Repository)
		if err != nil {
			return nil, fmt.Errorf("forgejo writers of %s: %w", p.Repository, err)
		}
		return writers, nil
	}
	return f.RepoWriters(ctx, p.Repo(), token)
}

// ForgejoToken is a minted token. Secret is returned once by Forgejo and
// never persisted by the factory beyond the task secret.
type ForgejoToken struct {
	ID     int64
	Secret string
}

// MintToken mints a bot token limited to one scope ("read:repository" or
// "write:repository") on exactly the given repositories.
func (f *Forgejo) MintToken(ctx context.Context, name, scope string, repos []kernel.Repo) (ForgejoToken, error) {
	var tok ForgejoToken
	if len(repos) == 0 {
		return tok, fmt.Errorf("forgejo mint %s: at least one repository is required", name)
	}
	payload, err := json.Marshal(map[string]any{
		"name":         name,
		"scopes":       []string{scope},
		"repositories": repos,
	})
	if err != nil {
		return tok, err
	}
	body, err := f.Call(ctx, http.MethodPost,
		fmt.Sprintf("/api/v1/users/%s/tokens", f.BotUser), payload, http.StatusCreated)
	if err != nil {
		return tok, err
	}
	var res struct {
		ID   int64  `json:"id"`
		SHA1 string `json:"sha1"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return tok, fmt.Errorf("forgejo mint %s: %w", name, err)
	}
	if res.ID == 0 || res.SHA1 == "" {
		return tok, fmt.Errorf("forgejo mint %s: response carries no token secret", name)
	}
	return ForgejoToken{ID: res.ID, Secret: res.SHA1}, nil
}

// TokenRef is a listed token: enough to find a task's tokens by name and
// revoke them, without ever seeing the secret again.
type TokenRef struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// ListTokens lists the bot user's tokens. The runner uses it to reconcile
// tokens by name: completion and the boot sweep must revoke a task's token
// even when the mint's ID was lost to a crash.
func (f *Forgejo) ListTokens(ctx context.Context) ([]TokenRef, error) {
	return GetPages[TokenRef](ctx, f.Call, fmt.Sprintf("/api/v1/users/%s/tokens?", f.BotUser))
}

// GetPages reads every page of a paged Forgejo list through call; path
// ends in ? or &.
// A page may hold fewer items than the limit asked for (the server caps
// it at its MAX_RESPONSE_ITEMS), so only an empty page ends the list.
func GetPages[T any](ctx context.Context, call func(context.Context, string, string, []byte, int) ([]byte, error), path string) ([]T, error) {
	all, _, err := GetPagesUpTo[T](ctx, call, path, 0)
	return all, err
}

// GetPagesUpTo reads the pages of the list as GetPages does, at most max
// of them (0 every one); more is true when it stopped at max with items
// on the last page it read.
func GetPagesUpTo[T any](ctx context.Context, call func(context.Context, string, string, []byte, int) ([]byte, error), path string, max int) (all []T, more bool, err error) {
	for page := 1; max == 0 || page <= max; page++ {
		body, err := call(ctx, http.MethodGet, fmt.Sprintf("%spage=%d&limit=50", path, page), nil, http.StatusOK)
		if err != nil {
			return nil, false, err
		}
		var items []T
		if err := json.Unmarshal(body, &items); err != nil {
			return nil, false, fmt.Errorf("forgejo GET %s: %w", path, err)
		}
		if len(items) == 0 {
			return all, false, nil
		}
		all = append(all, items...)
	}
	return all, true, nil
}

// RevokeToken deletes a token. A 404 means it is already gone — a revoke
// racing another revoke (or a completion retry) has nothing left to do.
func (f *Forgejo) RevokeToken(ctx context.Context, id int64) error {
	_, err := f.Call(ctx, http.MethodDelete,
		fmt.Sprintf("/api/v1/users/%s/tokens/%d", f.BotUser, id), nil, http.StatusNoContent)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil
	}
	return err
}

// RevokeTokenNamed revokes the bot's tokens named name, so a mint of that
// name cannot meet the one-token-per-name limit: the leftover of a session
// whose cleanup never ran — factoryd lost mid-session, its end detached —
// must not block the fresh mint its successor's ask names.
func (f *Forgejo) RevokeTokenNamed(ctx context.Context, name string) error {
	refs, err := f.ListTokens(ctx)
	if err != nil {
		return fmt.Errorf("list tokens: %w", err)
	}
	for _, ref := range refs {
		if ref.Name != name {
			continue
		}
		if err := f.RevokeToken(ctx, ref.ID); err != nil {
			return err
		}
	}
	return nil
}

func (f *Forgejo) Call(ctx context.Context, method, path string, payload []byte, wantStatus int) ([]byte, error) {
	return f.do(ctx, method, path, payload, wantStatus, f.callAuth())
}

// callAuth is call's credentials: the client's token, else the bot's login.
func (f *Forgejo) callAuth() func(*http.Request) {
	if f.token != "" {
		return func(r *http.Request) { r.Header.Set("Authorization", "token "+f.token) }
	}
	return func(r *http.Request) { r.SetBasicAuth(f.BotUser, f.BotPassword) }
}

// orgCall authenticates with the org-read token.
func (f *Forgejo) orgCall(ctx context.Context, method, path string, payload []byte, wantStatus int) ([]byte, error) {
	return f.do(ctx, method, path, payload, wantStatus, func(r *http.Request) {
		r.Header.Set("Authorization", "token "+f.CIOrgToken)
	})
}

// ErrAnswerTooLong is an answer past its read limit, which the error that
// wraps it names: an error for every caller.
var ErrAnswerTooLong = errors.New("the answer is longer than its read limit")

// MaxForgejoAnswer bounds a Forgejo answer factoryd reads.
const MaxForgejoAnswer = 1 << 20

// maxIssueComments bounds the read of one issue's comments. Forgejo
// answers them all at once, by time and never by page, and an older plan's
// issue holds a comment of its whole plan, about 200 KiB, per revision.
const maxIssueComments = 64 << 20

// forgejoTimeout bounds a Forgejo call but the diff read (diffReadTimeout).
const forgejoTimeout = 15 * time.Second

// anySuccess as do's wantStatus admits every 2xx answer.
const anySuccess = 0

func (f *Forgejo) do(ctx context.Context, method, path string, payload []byte, wantStatus int, auth func(*http.Request)) ([]byte, error) {
	return f.doLimit(ctx, method, path, payload, wantStatus, auth, MaxForgejoAnswer, forgejoTimeout)
}

// doLimit is do with an answer of at most limit bytes: a longer one is cut
// there and ErrAnswerTooLong. A nil f.HTTP gets a client of timeout.
func (f *Forgejo) doLimit(ctx context.Context, method, path string, payload []byte, wantStatus int, auth func(*http.Request), limit int, timeout time.Duration) ([]byte, error) {
	var reader io.Reader
	if payload != nil {
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, f.BaseURL+path, reader) // #nosec G704 -- false positive: gosec maps the ctx of DropOpenDependencies' interface calls onto the receiver; the host is the configured BaseURL and every path is an /api/v1 literal
	if err != nil {
		return nil, err
	}
	auth(req)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	client := f.HTTP
	if client == nil {
		client = &http.Client{Timeout: timeout}
	}
	res, err := client.Do(req) // #nosec G704 -- the request built above; see the note there
	if err != nil {
		return nil, awayError{fmt.Errorf("forgejo %s %s: %w", method, path, err)}
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, int64(limit)+1))
	if err != nil {
		return nil, awayError{fmt.Errorf("forgejo %s %s: %w", method, path, err)}
	}
	var tooLong error
	if len(body) > limit {
		body, tooLong = body[:limit], fmt.Errorf("forgejo %s %s: %w of %d bytes", method, path, ErrAnswerTooLong, limit)
	}
	if res.StatusCode != wantStatus && (wantStatus != anySuccess || res.StatusCode/100 != 2) {
		quoted := redact.New(requestCredential(req)).Values(string(body))
		switch res.StatusCode {
		case http.StatusNotFound:
			var msg struct {
				Message string `json:"message"`
			}
			if json.Unmarshal(body, &msg) == nil && msg.Message == "FileCommitsCount" {
				return nil, fmt.Errorf("%s %s: %w: %w", method, path, kube.ErrForgejoNotFound, errNoCommitsForPath)
			}
			return nil, fmt.Errorf("%s %s: %w", method, path, kube.ErrForgejoNotFound)
		case http.StatusRequestTimeout, http.StatusConflict, http.StatusTooManyRequests:
		default:
			if res.StatusCode >= 400 && res.StatusCode < 500 {
				refused := kube.ErrRefused
				switch res.StatusCode {
				case http.StatusForbidden:
					refused = kube.ErrForgejoForbidden
				case http.StatusGone:
					refused = kube.ErrForgejoGone
				case http.StatusUnprocessableEntity:
					refused = kube.ErrForgejoUnprocessable
				}
				return nil, fmt.Errorf("forgejo %s %s: %w: status %d: %s", method, path, refused, res.StatusCode, quoted)
			}
		}
		err := fmt.Errorf("forgejo %s %s: status %d: %s", method, path, res.StatusCode, quoted)
		if res.StatusCode != http.StatusConflict {
			err = awayError{err}
		}
		return nil, err
	}
	return body, tooLong
}

// requestCredential is the secret req carries: the value of its
// Authorization header, else its basic-auth password.
func requestCredential(req *http.Request) string {
	if _, pw, ok := req.BasicAuth(); ok {
		return pw
	}
	_, value, _ := strings.Cut(req.Header.Get("Authorization"), " ")
	return value
}

// RepoWriters lists the users who may write the repository's code, the
// users the trust gate lets steer a task: members of the owner org's
// teams with write or more on the code unit of this repository, and direct
// collaborators with write or more. Forgejo shows no collaborator's
// permission to a scoped token (the per-user endpoint refuses every one
// that is not a site admin's), so a collaborator
// counts by being on the assignee list (write or more, or a team's pull
// request read) and in no team without code write, which could be what
// put them there: such a collaborator fails closed. The org-read token
// reads the teams, their repositories and members; token,
// the project's read token, reads the collaborators and assignees. An
// owner that is no organization has no team list, and the gate trusts no
// one.
func (f *Forgejo) RepoWriters(ctx context.Context, r kernel.Repo, token string) ([]string, error) {
	owner, repo := r.Owner, r.Name
	type user struct {
		Login string `json:"login"`
	}
	type repository struct {
		FullName string `json:"full_name"`
	}
	fail := func(err error) ([]string, error) {
		return nil, fmt.Errorf("forgejo writers of %s/%s: %w", owner, repo, err)
	}
	logins := func(users []user) map[string]bool {
		set := map[string]bool{}
		for _, u := range users {
			set[u.Login] = true
		}
		return set
	}
	teams, err := GetPages[struct {
		ID       int64             `json:"id"`
		AllRepos bool              `json:"includes_all_repositories"`
		UnitsMap map[string]string `json:"units_map"`
	}](ctx, f.orgCall, fmt.Sprintf("/api/v1/orgs/%s/teams?", owner))
	if err != nil {
		return fail(err)
	}
	full := owner + "/" + repo
	writers, others := map[string]bool{}, map[string]bool{}
	for _, t := range teams {
		if !t.AllRepos {
			repos, err := GetPages[repository](ctx, f.orgCall, fmt.Sprintf("/api/v1/teams/%d/repos?", t.ID))
			if err != nil {
				return fail(err)
			}
			if !slices.Contains(repos, repository{full}) {
				continue
			}
		}
		members, err := GetPages[user](ctx, f.orgCall, fmt.Sprintf("/api/v1/teams/%d/members?", t.ID))
		if err != nil {
			return fail(err)
		}
		into := others
		// the unit, never the team's aggregate permission: Forgejo sets that
		// to the lowest unit mode, "write" for an issue-write team without
		// code; an admin or owner team lists every unit at its mode
		if codeWrite(t.UnitsMap["repo.code"]) {
			into = writers
		}
		maps.Copy(into, logins(members))
	}
	collaborators, err := assignedCollaborators(ctx, f.TokenCall(token), full)
	if err != nil {
		return fail(err)
	}
	for _, login := range collaborators {
		if !others[login] {
			writers[login] = true
		}
	}
	return slices.Sorted(maps.Keys(writers)), nil
}

// assignedCollaborators are the collaborators of repository full who are
// also assignees: write or more, or a team's pull request read.
func assignedCollaborators(ctx context.Context, call func(context.Context, string, string, []byte, int) ([]byte, error), full string) ([]string, error) {
	type user struct {
		Login string `json:"login"`
	}
	body, err := call(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%s/assignees", full), nil, http.StatusOK)
	if err != nil {
		return nil, err
	}
	var assignees []user
	if err := json.Unmarshal(body, &assignees); err != nil {
		return nil, err
	}
	collaborators, err := GetPages[user](ctx, call, fmt.Sprintf("/api/v1/repos/%s/collaborators?", full))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, c := range collaborators {
		if slices.ContainsFunc(assignees, func(a user) bool { return a.Login == c.Login }) {
			out = append(out, c.Login)
		}
	}
	return out, nil
}

// codeWrite is a Forgejo access mode of write or more.
func codeWrite(mode string) bool {
	return mode == "write" || mode == "admin" || mode == "owner"
}

// CIJob is one Forgejo Actions job for a runner label (task 41: the
// `pr-untrusted` label routes pull-request jobs to the ephemeral gVisor
// runner). TaskID is set once a
// runner picked the job up: the id of its actions/tasks entry. Handle
// names the job's current attempt, which a runner may ask for alone.
type CIJob struct {
	ID     int64    `json:"id"`
	RunID  int64    `json:"run_id"`
	Name   string   `json:"name"`
	RunsOn []string `json:"runs_on"`
	Status string   `json:"status"`
	TaskID int64    `json:"task_id"`
	Handle string   `json:"handle"`
}

// RunJobs lists owner/repo's Actions jobs carrying label, "" for every label, in every state
// the endpoint returns: it has no status filter. Only a job Forgejo marked
// "waiting" may get a runner; running or already-done jobs matching the
// label must not. The spawner names one namespace per job id (its
// idempotency key), but the runner it starts registers by label only and
// the server, not the caller, assigns it whichever waiting job it serves.
func (f *Forgejo) RunJobs(ctx context.Context, repo kernel.Repo, token string, label string) ([]CIJob, error) {
	path := fmt.Sprintf("/api/v1/repos/%s/actions/runners/jobs", repo)
	if label != "" {
		path += "?labels=" + url.QueryEscape(label)
	}
	body, err := f.TokenCall(token)(ctx, http.MethodGet, path, nil, http.StatusOK)
	if err != nil {
		return nil, err
	}
	var all []CIJob
	if err := json.Unmarshal(body, &all); err != nil {
		return nil, fmt.Errorf("forgejo run jobs: %w", err)
	}
	return all, nil
}

// ActionTask is one entry of actions/tasks: a job a runner picked up.
// Forgejo sets RunStartedAt equal to CreatedAt, so the entry cannot tell
// queue time from run time; UpdatedAt of a finished task is its finish.
type ActionTask struct {
	ID           int64     `json:"id"`
	Name         string    `json:"name"`
	HeadSHA      string    `json:"head_sha"`
	RunNumber    int64     `json:"run_number"`
	Event        string    `json:"event"`
	Status       string    `json:"status"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	RunStartedAt time.Time `json:"run_started_at"`
}

func (t ActionTask) Finished() bool { return DoneStatus(t.Status) }

// DoneStatus is a final Actions status.
func DoneStatus(status string) bool {
	switch status {
	case "success", "failure", "cancelled", "skipped":
		return true
	}
	return false
}

// RunSeconds is a finished task's run time.
func (t ActionTask) RunSeconds() float64 { return t.UpdatedAt.Sub(t.RunStartedAt).Seconds() }

// ActionTasks reads one page (from 1) of owner/repo's actions/tasks,
// newest first.
func (f *Forgejo) ActionTasks(ctx context.Context, token, owner, repo string, page int) ([]ActionTask, error) {
	path := fmt.Sprintf("/api/v1/repos/%s/%s/actions/tasks?page=%d&limit=%d", owner, repo, page, actionTasksPage)
	body, err := f.TokenCall(token)(ctx, http.MethodGet, path, nil, http.StatusOK)
	if err != nil {
		return nil, err
	}
	var res struct {
		Entries []ActionTask `json:"workflow_runs"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, fmt.Errorf("forgejo actions tasks: %w", err)
	}
	return res.Entries, nil
}

const actionTasksPage = 50

// ActionRun is one entry of actions/runs. Status aggregates every job of
// the run, those still blocked or waiting included: waiting while no job
// runs and one waits for a runner. Created is when the event (the push)
// created the run, Started when a runner took its first job, Stopped when
// its last job finished.
type ActionRun struct {
	ID    int64 `json:"id"`
	Index int64 `json:"index_in_repo"` // the run number
	// WorkflowID is the workflow's file name, such as ci.yml
	WorkflowID string `json:"workflow_id"`
	CommitSHA  string `json:"commit_sha"`
	PrettyRef  string `json:"prettyref"` // the short name of a push run's branch or tag
	Event      string `json:"event"`
	// TriggerEvent is what started the run, always set. Event is not it:
	// Forgejo 17 leaves Event empty for a dispatched run, and a scheduled run reads push
	// in Event, schedule here
	TriggerEvent string    `json:"trigger_event"`
	Status       string    `json:"status"`
	Created      time.Time `json:"created"`
	Started      time.Time `json:"started"`
	Stopped      time.Time `json:"stopped"`
	// EventPayload is the webhook payload that created the run, as JSON
	EventPayload string `json:"event_payload"`
}

func (r ActionRun) Finished() bool { return DoneStatus(r.Status) }

// PullNumber is the pull request a pull_request run checks, from its
// payload; 0 for a run of another event.
func (r ActionRun) PullNumber() int64 {
	var p struct {
		Number int64 `json:"number"`
	}
	if r.Event != "pull_request" || json.Unmarshal([]byte(r.EventPayload), &p) != nil {
		return 0
	}
	return p.Number
}

// ActionRunByID reads owner/repo's action run runID.
func (f *Forgejo) ActionRunByID(ctx context.Context, token, owner, repo string, runID int64) (ActionRun, error) {
	body, err := f.TokenCall(token)(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%s/%s/actions/runs/%d", owner, repo, runID), nil, http.StatusOK)
	if err != nil {
		return ActionRun{}, err
	}
	var run ActionRun
	if err := json.Unmarshal(body, &run); err != nil {
		return ActionRun{}, fmt.Errorf("forgejo run %d of %s/%s: %w", runID, owner, repo, err)
	}
	return run, nil
}

// CancelActionRun cancels owner/repo's action run runID, its waiting and
// running jobs with it.
func (f *Forgejo) CancelActionRun(ctx context.Context, token, owner, repo string, runID int64) error {
	_, err := f.TokenCall(token)(ctx, http.MethodPost, fmt.Sprintf("/api/v1/repos/%s/%s/actions/runs/%d/cancel", owner, repo, runID), nil, anySuccess)
	return err
}

// OnMain reports whether the run's payload names the branch main. PrettyRef
// reads "main" for a tag named main too.
func (r ActionRun) OnMain() bool {
	var p struct {
		Ref string `json:"ref"`
	}
	return json.Unmarshal([]byte(r.EventPayload), &p) == nil && p.Ref == "refs/heads/"+kernel.MainBranch
}

// RunsPage is how many runs one read of the runs list asks for: a run
// carries its event payload, so a page of 20 answers about 470 KB and a
// page of 50 passes MaxForgejoAnswer.
// Walking pages by (page-1)*n needs the forge to honor the limit asked.
const RunsPage = 20

// ActionRuns reads owner/repo's actions/runs, newest first, filtered by
// query (page, limit, event, head_sha, ...). Forgejo 15 honours limit only
// with a page, so page 1 is asked when query names none. Forgejo files a
// scheduled run under event push (run 1241 was one), so a query
// for an event drops the runs another trigger started: a push run is one
// a push made.
func (f *Forgejo) ActionRuns(ctx context.Context, token, owner, repo string, query url.Values) ([]ActionRun, error) {
	if query.Get("page") == "" {
		query = maps.Collect(maps.All(query))
		query.Set("page", "1")
	}
	body, err := f.TokenCall(token)(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%s/%s/actions/runs?%s", owner, repo, query.Encode()), nil, http.StatusOK)
	if err != nil {
		return nil, err
	}
	var res struct {
		Entries []ActionRun `json:"workflow_runs"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, fmt.Errorf("forgejo actions runs: %w", err)
	}
	if event := query.Get("event"); event != "" {
		res.Entries = slices.DeleteFunc(res.Entries, func(r ActionRun) bool { return r.TriggerEvent != "" && r.TriggerEvent != event })
	}
	return res.Entries, nil
}

// companionWindow bounds the commits listing the companion head read
// uses; the pin verdict has no window, the commits listing answers
// however far main has moved past the pin.
const companionWindow = 50

// defaultCommits lists the newest commits of r's default branch, newest
// first, as bare shas.
func (f *Forgejo) defaultCommits(ctx context.Context, token string, r kernel.Repo) ([]string, error) {
	body, err := f.TokenCall(token)(ctx, http.MethodGet,
		fmt.Sprintf("/api/v1/repos/%s/%s/commits?limit=%d", r.Owner, r.Name, companionWindow), nil, http.StatusOK)
	if err != nil {
		return nil, fmt.Errorf("companion %s: %w", r, err)
	}
	var commits []struct {
		SHA string `json:"sha"`
	}
	if err := json.Unmarshal(body, &commits); err != nil || len(commits) == 0 {
		return nil, fmt.Errorf("companion %s: no commits on the default branch (%v)", r, err)
	}
	shas := make([]string, len(commits))
	for i, c := range commits {
		shas[i] = c.SHA
	}
	return shas, nil
}

// MainAtLeast reports whether r's default branch holds sha at or after
// it, with the branch's head, however far main has moved past the pin. A
// token that cannot read the repository is an error naming the companion, not a verdict.
func (f *Forgejo) MainAtLeast(ctx context.Context, token string, r kernel.Repo, sha string) (bool, string, error) {
	head, err := f.DefaultHead(ctx, token, r)
	if err != nil {
		return false, "", err
	}
	met, err := holds(ctx, f.TokenCall(token), r, head, sha)
	if err != nil {
		return false, "", fmt.Errorf("companion %s: %w", r, err)
	}
	return met, head, nil
}

// Holds reports whether head's history in r holds sha, head itself
// included, as the bot reads r.
func (f *Forgejo) Holds(ctx context.Context, r kernel.Repo, head, sha string) (bool, error) {
	return holds(ctx, f.Call, r, head, sha)
}

// holds lists one commit of sha's history that head's lacks: none, and
// head holds sha. The listing carries no commit bodies; a sha the
// repository does not know is Forgejo's 404.
func holds(ctx context.Context, call func(context.Context, string, string, []byte, int) ([]byte, error), r kernel.Repo, head, sha string) (bool, error) {
	body, err := call(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%s/%s/commits?%s", r.Owner, r.Name,
		commitsQuery(sha, head, url.Values{"limit": {"1"}})), nil, http.StatusOK)
	if err != nil {
		return false, err
	}
	var commits []struct{}
	if err := json.Unmarshal(body, &commits); err != nil {
		return false, fmt.Errorf("commits of %s not in %s: %w", sha, head, err)
	}
	return len(commits) == 0, nil
}

// DefaultHead is the head of r's default branch, the pin a plan filing
// stamps on its cards. A token that cannot read the repository is an
// error naming the companion, not an empty head.
func (f *Forgejo) DefaultHead(ctx context.Context, token string, r kernel.Repo) (string, error) {
	commits, err := f.defaultCommits(ctx, token, r)
	if err != nil {
		return "", err
	}
	return commits[0], nil
}

// ErrNoRerun is Forgejo's answer that it offers no re-run of an action
// run or job: a 404 from a Forgejo before 17, which has no rerun route, or
// a 403 to a token without the right, such as a read-only actions token.
var ErrNoRerun = errors.New("forgejo offers no re-run of an action run")

// RerunActionRun re-runs owner/repo's action run runID through Forgejo
// 17's rerun API; a 404 or a 403 answers ErrNoRerun.
func (f *Forgejo) RerunActionRun(ctx context.Context, token, owner, repo string, runID int64) error {
	_, err := f.TokenCall(token)(ctx, http.MethodPost, fmt.Sprintf("/api/v1/repos/%s/%s/actions/runs/%d/rerun", owner, repo, runID), nil, anySuccess)
	if errors.Is(err, kernel.ErrNotFound) || errors.Is(err, kube.ErrForgejoForbidden) {
		return fmt.Errorf("run %d of %s/%s: %w: %v", runID, owner, repo, ErrNoRerun, err)
	}
	return err
}

// ActionJob is one job of an action run as Forgejo 17's
// actions/runs/{run_id}/jobs lists it. Status is its latest attempt's, the
// outcome once done: the API has no conclusion of its own. Attempt is 1
// for the job's first run; a re-run raises it as it queues the job.
// Started is when a runner took it and Stopped when it ended, which only
// TimedRunJobs fills: zero before, and in every other list.
type ActionJob struct {
	ID      int64     `json:"id"`
	Name    string    `json:"name"`
	Status  string    `json:"status"`
	Attempt int64     `json:"attempt"`
	Started time.Time `json:"-"`
	Stopped time.Time `json:"-"`
}

// TimedRunJobs is ActionRunJobs of run, known by its ID, Index and CommitSHA,
// with each job's times. Forgejo's list of jobs holds none. But Forgejo writes a
// commit status at each change of a job, so they are read from the statuses of
// the run's commit, whose context is "<workflow> / <job> (<event>)". A job that
// runs again starts anew. Forgejo's sort highestindex puts the oldest first, and
// leastindex the newest.
func (f *Forgejo) TimedRunJobs(ctx context.Context, token, owner, repo string, run ActionRun) ([]ActionJob, error) {
	jobs, err := f.ActionRunJobs(ctx, token, owner, repo, run.ID)
	if err != nil {
		return nil, err
	}
	statuses, err := GetPages[CommitStatus](ctx, f.Call, fmt.Sprintf("/api/v1/repos/%s/%s/commits/%s/statuses?sort=highestindex&", owner, repo, run.CommitSHA))
	if err != nil {
		return nil, fmt.Errorf("the job times of run %d: %w", run.Index, err)
	}
	ofRun := fmt.Sprintf("/%s/%s/actions/runs/%d/jobs/", owner, repo, run.Index)
	for _, s := range statuses {
		i := slices.IndexFunc(jobs, func(j ActionJob) bool { return strings.Contains(s.Context, " / "+j.Name+" (") })
		if i < 0 || !strings.Contains(s.TargetURL, ofRun) {
			continue
		}
		switch j := &jobs[i]; {
		case s.State != "pending":
			j.Stopped = s.Created
		case s.Description == "Has started running":
			j.Started, j.Stopped = s.Created, time.Time{}
		default:
			j.Started, j.Stopped = time.Time{}, time.Time{}
		}
	}
	return jobs, nil
}

// ActionRunJobs lists the jobs of owner/repo's action run runID, the id
// actions/runs answers, not the run's number.
func (f *Forgejo) ActionRunJobs(ctx context.Context, token, owner, repo string, runID int64) ([]ActionJob, error) {
	body, err := f.TokenCall(token)(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%s/%s/actions/runs/%d/jobs", owner, repo, runID), nil, http.StatusOK)
	if err != nil {
		return nil, err
	}
	var jobs []ActionJob
	if err := json.Unmarshal(body, &jobs); err != nil {
		return nil, fmt.Errorf("forgejo jobs of run %d of %s/%s: %w", runID, owner, repo, err)
	}
	return jobs, nil
}

// RerunActionJob re-runs owner/repo's done job jobID, and the jobs that
// need it, through Forgejo 17's rerun API; a 404 or a 403 answers
// ErrNoRerun.
func (f *Forgejo) RerunActionJob(ctx context.Context, token, owner, repo string, jobID int64) error {
	_, err := f.TokenCall(token)(ctx, http.MethodPost, fmt.Sprintf("/api/v1/repos/%s/%s/actions/jobs/%d/rerun", owner, repo, jobID), nil, anySuccess)
	if errors.Is(err, kernel.ErrNotFound) || errors.Is(err, kube.ErrForgejoForbidden) {
		return fmt.Errorf("job %d of %s/%s: %w: %v", jobID, owner, repo, ErrNoRerun, err)
	}
	return err
}

// RedJobs are the failed and cancelled jobs of jobs.
func RedJobs(jobs []ActionJob) []ActionJob {
	return slices.DeleteFunc(slices.Clone(jobs), func(j ActionJob) bool { return j.Status != "failure" && j.Status != "cancelled" })
}

// RerunRedOnce is RerunRed once: false with no call when red is empty or holds a
// re-run already (attempt 2 and up), the one re-run spent.
func (f *Forgejo) RerunRedOnce(ctx context.Context, token, owner, repo string, runID int64, red []ActionJob) (bool, error) {
	if len(red) == 0 || slices.ContainsFunc(red, func(j ActionJob) bool { return j.Attempt > 1 }) {
		return false, nil
	}
	err := f.RerunRed(ctx, token, owner, repo, runID, red)
	return err == nil, err
}

// RerunRed re-runs red, the failed and cancelled jobs of run runID, through
// RerunActionJob. A job's re-run re-runs the jobs that need it, so a red job it
// queued is left to it. The first refusal stops it, named by its job.
func (f *Forgejo) RerunRed(ctx context.Context, token, owner, repo string, runID int64, red []ActionJob) error {
	queued := map[int64]bool{}
	for i, j := range red {
		if queued[j.ID] {
			continue
		}
		if err := f.RerunActionJob(ctx, token, owner, repo, j.ID); err != nil {
			return fmt.Errorf("re-run job %s: %w", j.Name, err)
		}
		if i == len(red)-1 {
			break
		}
		jobs, err := f.ActionRunJobs(ctx, token, owner, repo, runID)
		if err != nil {
			return fmt.Errorf("the jobs of run %d after the re-run of job %s: %w", runID, j.Name, err)
		}
		for _, x := range jobs {
			queued[x.ID] = queued[x.ID] || !DoneStatus(x.Status)
		}
	}
	return nil
}

// ActionStep is one step of a job's latest attempt as Forgejo 17's
// actions/jobs/{job_id} lists it. Number 0 is "Set up job", the last
// number is "Complete job", and the workflow's steps lie between. Number
// is what jobLogPath's step takes.
type ActionStep struct {
	Number int64  `json:"number"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

// ActionJobSteps reads the steps of owner/repo's job jobID and the attempt
// they belong to, the job's latest. A job no runner took lists none.
func (f *Forgejo) ActionJobSteps(ctx context.Context, token, owner, repo string, jobID int64) (attempt int64, steps []ActionStep, err error) {
	body, err := f.TokenCall(token)(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%s/%s/actions/jobs/%d", owner, repo, jobID), nil, http.StatusOK)
	if err != nil {
		return 0, nil, err
	}
	var job struct {
		Attempt int64        `json:"attempt"`
		Steps   []ActionStep `json:"steps"`
	}
	if err := json.Unmarshal(body, &job); err != nil {
		return 0, nil, fmt.Errorf("forgejo job %d of %s/%s: %w", jobID, owner, repo, err)
	}
	return job.Attempt, job.Steps, nil
}

// WholeLog is jobLogPath's step for the job's whole log.
const WholeLog = -1

// jobLogPath is the API path of the log of owner/repo's job jobID at
// attempt: the whole log, or only the lines of step number step.
func jobLogPath(owner, repo string, jobID, attempt, step int64) string {
	path := fmt.Sprintf("/api/v1/repos/%s/%s/actions/jobs/%d/logs?attempt=%d", owner, repo, jobID, attempt)
	if step != WholeLog {
		path += fmt.Sprintf("&step=%d", step)
	}
	return path
}

// ActionJobLog reads the last tail bytes of the log of owner/repo's job
// jobID at attempt, or of its step (jobLogPath), through Forgejo's job log
// API: a suffix Range, which the API serves, so a long log's head never
// crosses. A log cut there starts mid-line.
func (f *Forgejo) ActionJobLog(ctx context.Context, token, owner, repo string, jobID, attempt, step int64, tail int) ([]byte, error) {
	return f.do(ctx, http.MethodGet, jobLogPath(owner, repo, jobID, attempt, step), nil, anySuccess, func(r *http.Request) {
		r.Header.Set("Authorization", "token "+token)
		r.Header.Set("Range", fmt.Sprintf("bytes=-%d", tail))
	})
}

// ErrLogCut is what ScanActionJobLog answers when the log is longer than
// its limit: the lines before the limit were passed on, the line the limit
// falls in was not.
var ErrLogCut = errors.New("the log is longer than the limit")

// ScanActionJobLog reads the whole log of owner/repo's job jobID at attempt,
// or of its step (jobLogPath), through Forgejo's job log API, line by line
// into line, never holding it: a line keeps its first jobLogLine bytes, and
// a log past limit bytes ends the read with ErrLogCut. Only whole lines
// pass, except one cut at jobLogLine bytes: a read that fails mid-line
// drops that line.
func (f *Forgejo) ScanActionJobLog(ctx context.Context, token, owner, repo string, jobID, attempt, step, limit int64, line func(string)) error {
	path := jobLogPath(owner, repo, jobID, attempt, step)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.BaseURL+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "token "+token)
	client := f.HTTP
	if client == nil {
		client = &http.Client{Timeout: logScanTimeout}
	}
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("forgejo GET %s: %w", path, err)
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("forgejo GET %s: status %d", path, res.StatusCode)
	}
	rd := bufio.NewReaderSize(io.LimitReader(res.Body, limit+1), jobLogLine)
	var off int64
	for {
		b, err := rd.ReadSlice('\n')
		off += int64(len(b))
		head := string(b)
		for errors.Is(err, bufio.ErrBufferFull) {
			b, err = rd.ReadSlice('\n')
			off += int64(len(b))
		}
		switch {
		case off > limit:
			return ErrLogCut
		case err != nil && !errors.Is(err, io.EOF):
			return fmt.Errorf("forgejo GET %s: %w", path, err)
		case head != "":
			line(head)
		}
		if err != nil {
			return nil
		}
	}
}

// jobLogLine is what a streamed log line keeps; logScanTimeout bounds one
// read of a whole job log, and stays under failedTestsBudget.
const (
	jobLogLine     = 8 << 10
	logScanTimeout = 40 * time.Second
)

// DispatchWorkflow runs workflow, a file of repo's .forgejo/workflows/, on
// ref with inputs through token (workflow_dispatch).
func (f *Forgejo) DispatchWorkflow(ctx context.Context, token string, repo kernel.Repo, workflow, ref string, inputs map[string]string) error {
	_, err := f.TokenCall(token)(ctx, http.MethodPost, fmt.Sprintf("/api/v1/repos/%s/actions/workflows/%s/dispatches", repo, url.PathEscape(workflow)),
		MustJSON(map[string]any{"ref": ref, "inputs": inputs}), anySuccess)
	return err
}

// LatestCommit is the newest commit on branch that touched path, and its
// first parent ("" for a root commit).
func (f *Forgejo) LatestCommit(ctx context.Context, owner, repo, branch, path string) (sha, parent string, err error) {
	q := url.Values{"sha": {branch}, "path": {path}, "limit": {"1"}, "stat": {"false"}, "verification": {"false"}, "files": {"false"}}
	body, err := f.Call(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%s/%s/commits?%s", owner, repo, q.Encode()), nil, http.StatusOK)
	if err != nil {
		return "", "", err
	}
	var commits []struct {
		SHA     string `json:"sha"`
		Parents []struct {
			SHA string `json:"sha"`
		} `json:"parents"`
	}
	if err := json.Unmarshal(body, &commits); err != nil {
		return "", "", fmt.Errorf("forgejo commits of %s: %w", path, err)
	}
	if len(commits) == 0 || commits[0].SHA == "" {
		return "", "", fmt.Errorf("forgejo: no commit on %s touched %s", branch, path)
	}
	if len(commits[0].Parents) > 0 {
		parent = commits[0].Parents[0].SHA
	}
	return commits[0].SHA, parent, nil
}

// LatestCommitSubject is the newest commit on branch that touched path and
// its subject.
func (f *Forgejo) LatestCommitSubject(ctx context.Context, owner, repo, branch, path string) (sha, subject string, err error) {
	q := url.Values{"sha": {branch}, "path": {path}, "limit": {"1"}, "stat": {"false"}, "verification": {"false"}, "files": {"false"}}
	body, err := f.Call(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%s/%s/commits?%s", owner, repo, q.Encode()), nil, http.StatusOK)
	if err != nil {
		return "", "", err
	}
	var commits []struct {
		SHA    string `json:"sha"`
		Commit struct {
			Message string `json:"message"`
		} `json:"commit"`
	}
	if err := json.Unmarshal(body, &commits); err != nil {
		return "", "", fmt.Errorf("forgejo commits of %s: %w", path, err)
	}
	if len(commits) == 0 || commits[0].SHA == "" {
		return "", "", fmt.Errorf("forgejo: no commit on %s touched %s", branch, path)
	}
	return commits[0].SHA, textutil.FirstLine(commits[0].Commit.Message), nil
}

// CommitParent is sha's first parent, "" for a root commit.
func (f *Forgejo) CommitParent(ctx context.Context, owner, repo, sha string) (string, error) {
	body, err := f.Call(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%s/%s/git/commits/%s", owner, repo, sha), nil, http.StatusOK)
	if err != nil {
		return "", err
	}
	var res struct {
		Parents []struct {
			SHA string `json:"sha"`
		} `json:"parents"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return "", fmt.Errorf("forgejo commit %s/%s %s: %w", owner, repo, sha, err)
	}
	if len(res.Parents) == 0 {
		return "", nil
	}
	return res.Parents[0].SHA, nil
}

// FileAt reads path at ref.
func (f *Forgejo) FileAt(ctx context.Context, owner, repo, ref, path string) ([]byte, error) {
	return f.Call(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%s/%s/raw/%s?ref=%s", owner, repo, (&url.URL{Path: path}).EscapedPath(), url.QueryEscape(ref)), nil, http.StatusOK)
}

// CIRunnerRegistration is a freshly registered ephemeral runner. Secret is
// returned once by Forgejo and never persisted beyond the pod's own runner
// registration secret.
type CIRunnerRegistration struct {
	ID     int64
	UUID   string
	Secret string
}

// RegisterCIRunner registers one ephemeral, single-job runner (task 41,
// "an ephemeral runner pod... that takes one job and exits").
// The registration API has no labels field — forgejo-runner declares its
// own labels when it connects with this token — so the caller configures
// the runner process itself with the label it must serve. Forgejo's
// scheduler, not this call, then decides which waiting job the runner
// instance actually serves.
func (f *Forgejo) RegisterCIRunner(ctx context.Context, repo kernel.Repo, token string, name string) (CIRunnerRegistration, error) {
	var reg CIRunnerRegistration
	payload, err := json.Marshal(map[string]any{
		"name":      name,
		"ephemeral": true,
	})
	if err != nil {
		return reg, err
	}
	path := fmt.Sprintf("/api/v1/repos/%s/actions/runners", repo)
	body, err := f.TokenCall(token)(ctx, http.MethodPost, path, payload, http.StatusCreated)
	if err != nil {
		return reg, err
	}
	var res struct {
		ID    int64  `json:"id"`
		UUID  string `json:"uuid"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return reg, fmt.Errorf("forgejo register ci runner %s: %w", name, err)
	}
	if res.ID == 0 || res.UUID == "" || res.Token == "" {
		return reg, fmt.Errorf("forgejo register ci runner %s: response carries no registration", name)
	}
	return CIRunnerRegistration{ID: res.ID, UUID: res.UUID, Secret: res.Token}, nil
}

// DeleteCIRunner removes a runner registration. A 404 means it is already
// gone — an ephemeral runner deregisters itself on exit, so cleanup racing
// that self-deregistration has nothing left to do.
func (f *Forgejo) DeleteCIRunner(ctx context.Context, repo kernel.Repo, token string, id int64) error {
	path := fmt.Sprintf("/api/v1/repos/%s/actions/runners/%d", repo, id)
	_, err := f.TokenCall(token)(ctx, http.MethodDelete, path, nil, http.StatusNoContent)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil
	}
	return err
}

// CIRunnerRef is one currently registered runner, enough to recover the job
// id spawn named it for and to delete it. RepoID is 0 for a runner of an
// organisation, and OwnerID as well for one of the whole instance.
type CIRunnerRef struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	OwnerID int64  `json:"owner_id"`
	RepoID  int64  `json:"repo_id"`
}

// ListCIRunners lists the currently registered runners that may take a job of
// owner/repo: its own, its organisation's and the instance's. It is
// Forgejo's own durable record of a registration: the reconciler's last
// resort for a runner spawn registered but crashed before writing anything
// local to recover it from.
func (f *Forgejo) ListCIRunners(ctx context.Context, repo kernel.Repo, token string) ([]CIRunnerRef, error) {
	// one page holds them all: factoryd runs far fewer pods than 50
	path := fmt.Sprintf("/api/v1/repos/%s/actions/runners?visible=true&page=1&limit=50", repo)
	body, err := f.TokenCall(token)(ctx, http.MethodGet, path, nil, http.StatusOK)
	if err != nil {
		return nil, err
	}
	var refs []CIRunnerRef
	if err := json.Unmarshal(body, &refs); err != nil {
		return nil, fmt.Errorf("forgejo list ci runners: %w", err)
	}
	return refs, nil
}

// IssueRef is a freshly filed issue: enough to store the link and report it
// back to a POST /tasks caller.
type IssueRef struct {
	Number int64
	URL    string
}

// CreateIssue files a new Forgejo issue (task 42: every task gets one, so
// the factory's task list stays visible and actionable from the repo itself).
func (f *Forgejo) CreateIssue(ctx context.Context, owner, repo, title, body string) (IssueRef, error) {
	payload, err := json.Marshal(map[string]any{"title": title, "body": body})
	if err != nil {
		return IssueRef{}, err
	}
	path := fmt.Sprintf("/api/v1/repos/%s/%s/issues", owner, repo)
	resBody, err := f.Call(ctx, http.MethodPost, path, payload, http.StatusCreated)
	if err != nil {
		return IssueRef{}, err
	}
	var res struct {
		Number  int64  `json:"number"`
		HTMLURL string `json:"html_url"`
	}
	if err := json.Unmarshal(resBody, &res); err != nil {
		return IssueRef{}, fmt.Errorf("forgejo create issue %s/%s: %w", owner, repo, err)
	}
	if res.Number == 0 {
		return IssueRef{}, fmt.Errorf("forgejo create issue %s/%s: response carries no issue number", owner, repo)
	}
	return IssueRef{Number: res.Number, URL: res.HTMLURL}, nil
}

// RepoLabel is one label defined on a repository.
type RepoLabel struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// ListLabels lists owner/repo's currently defined labels, all pages.
func (f *Forgejo) ListLabels(ctx context.Context, owner, repo string) ([]RepoLabel, error) {
	return GetPages[RepoLabel](ctx, f.Call, fmt.Sprintf("/api/v1/repos/%s/%s/labels?", owner, repo))
}

// CreateLabel defines a new repository label. color is a hex RGB string
// without a leading '#' ambiguity issue: Forgejo accepts "#RRGGBB".
func (f *Forgejo) CreateLabel(ctx context.Context, owner, repo, name, color string) error {
	payload, err := json.Marshal(map[string]any{"name": name, "color": color})
	if err != nil {
		return err
	}
	path := fmt.Sprintf("/api/v1/repos/%s/%s/labels", owner, repo)
	_, err = f.Call(ctx, http.MethodPost, path, payload, http.StatusCreated)
	return err
}

// EnsureLabels creates whichever of wanted (name -> color) does not already
// exist on owner/repo: Unchanged when none was missing. It must run at
// boot, before anything files an issue under one of these names or
// mirrors state onto one: Forgejo's issue-label endpoints resolve labels
// by name and silently drop any name that doesn't exist yet, so a label
// first used mid-mirror would vanish instead of applying.
func (f *Forgejo) EnsureLabels(ctx context.Context, owner, repo string, wanted map[string]string) (kube.Change, error) {
	existing, err := f.ListLabels(ctx, owner, repo)
	if err != nil {
		return "", fmt.Errorf("forgejo ensure labels %s/%s: %w", owner, repo, err)
	}
	have := make(map[string]bool, len(existing))
	for _, l := range existing {
		have[l.Name] = true
	}
	var missing []string
	for name := range wanted {
		if !have[name] {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		return kube.Unchanged, nil
	}
	slices.Sort(missing)
	var errs []error
	for _, name := range missing {
		if err := f.CreateLabel(ctx, owner, repo, name, wanted[name]); err != nil {
			errs = append(errs, fmt.Errorf("label %s: %w", name, err))
		}
	}
	return kube.Change(fmt.Sprintf("created %s", strings.Join(missing, ", "))), errors.Join(errs...)
}

// IssueLabels lists the names of the labels currently on issue number.
func (f *Forgejo) IssueLabels(ctx context.Context, owner, repo string, issueNumber int64) ([]string, error) {
	path := fmt.Sprintf("/api/v1/repos/%s/%s/issues/%d/labels", owner, repo, issueNumber)
	body, err := f.Call(ctx, http.MethodGet, path, nil, http.StatusOK)
	if err != nil {
		return nil, err
	}
	var labels []RepoLabel
	if err := json.Unmarshal(body, &labels); err != nil {
		return nil, fmt.Errorf("forgejo issue labels %s/%s#%d: %w", owner, repo, issueNumber, err)
	}
	names := make([]string, 0, len(labels))
	for _, l := range labels {
		names = append(names, l.Name)
	}
	return names, nil
}

// ReplaceIssueLabels sets issue number's full label set to exactly names.
func (f *Forgejo) ReplaceIssueLabels(ctx context.Context, owner, repo string, issueNumber int64, names []string) error {
	payload, err := json.Marshal(map[string]any{"labels": names})
	if err != nil {
		return err
	}
	path := fmt.Sprintf("/api/v1/repos/%s/%s/issues/%d/labels", owner, repo, issueNumber)
	_, err = f.Call(ctx, http.MethodPut, path, payload, http.StatusOK)
	return err
}

// SetStateLabel swaps issue number's state onto exactly one state/* label,
// leaving every other label untouched. This is the one mirror primitive:
// task 42 calls it for agent-run tasks, and task 43's workflow can call it
// directly with any state string for the human lane.
func (f *Forgejo) SetStateLabel(ctx context.Context, owner, repo string, issueNumber int64, state string) error {
	current, err := f.IssueLabels(ctx, owner, repo, issueNumber)
	if err != nil {
		return fmt.Errorf("forgejo set state label %s/%s#%d: %w", owner, repo, issueNumber, err)
	}
	next := make([]string, 0, len(current)+1)
	for _, name := range current {
		if strings.HasPrefix(name, "state/") {
			continue
		}
		next = append(next, name)
	}
	next = append(next, "state/"+state)
	return f.ReplaceIssueLabels(ctx, owner, repo, issueNumber, next)
}

// MirrorTaskState swaps a task's linked Forgejo issue onto exactly one
// state/* label. A task with no linked issue (IssueNumber == 0) has nothing
// to mirror. Mirroring failures are logged, never returned: a Forgejo
// hiccup must never fail the caller's own transition. The one helper behind
// every mirror call site: the runner (state/running), completion
// (state/done, state/failed, ...), and the webhook intake (state/queued,
// state/waiting-human).
func MirrorTaskState(ctx context.Context, forgejo *Forgejo, t kernel.Task, state string) {
	if t.IssueNumber == 0 {
		return
	}
	repo, err := kernel.SplitRepo(t.Repository)
	if err != nil {
		log.Printf("task %s: mirror state %s: %v", t.ID, state, err)
		return
	}
	if err := forgejo.SetStateLabel(ctx, repo.Owner, repo.Name, t.IssueNumber, state); err != nil {
		log.Printf("task %s: mirror state %s: %v", t.ID, state, err)
	}
}

// Fork is the bot's private fork of upstream: same name under the bot user.
// Agent branches live there, so a pull request's job token is read-only.
func (f *Forgejo) Fork(upstream kernel.Repo) kernel.Repo {
	return kernel.Repo{Owner: f.BotUser, Name: upstream.Name}
}

// EnsureFork creates the bot's fork of upstream if it is missing, switches
// the fork's Actions unit off (a session's write token must not be able to
// run workflows there by pushing the fork's main), and refuses a repository
// under that name that is not a private fork of upstream with Actions off.
func (f *Forgejo) EnsureFork(ctx context.Context, upstream kernel.Repo) error {
	fork := f.Fork(upstream)
	path := fmt.Sprintf("/api/v1/repos/%s/%s", fork.Owner, fork.Name)
	body, err := f.Call(ctx, http.MethodGet, path, nil, http.StatusOK)
	if errors.Is(err, kernel.ErrNotFound) {
		payload, _ := json.Marshal(map[string]string{"name": fork.Name})
		body, err = f.Call(ctx, http.MethodPost, fmt.Sprintf("/api/v1/repos/%s/%s/forks", upstream.Owner, upstream.Name), payload, http.StatusAccepted)
	}
	if err != nil {
		return err
	}
	var res struct {
		IsFork  bool `json:"fork"`
		Private bool `json:"private"`
		Actions bool `json:"has_actions"`
		Parent  struct {
			FullName string `json:"full_name"`
		} `json:"parent"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return fmt.Errorf("forgejo fork %s: %w", fork, err)
	}
	if res.Actions {
		payload, _ := json.Marshal(map[string]bool{"has_actions": false})
		if body, err = f.Call(ctx, http.MethodPatch, path, payload, http.StatusOK); err != nil {
			return err
		}
		if err := json.Unmarshal(body, &res); err != nil {
			return fmt.Errorf("forgejo fork %s: %w", fork, err)
		}
	}
	if !res.IsFork || res.Parent.FullName != upstream.String() || !res.Private || res.Actions {
		return fmt.Errorf("forgejo fork %s: not a private fork of %s with Actions off", fork, upstream)
	}
	return nil
}

// DeleteBranch deletes a branch. Absent means nothing to do (never pushed, or
// a retried Finish). Forgejo 15 answers DELETE on a missing branch with 500
// rather than 404, so the branch is looked up first.
func (f *Forgejo) DeleteBranch(ctx context.Context, owner, repo, branch string) error {
	path := fmt.Sprintf("/api/v1/repos/%s/%s/branches/%s", owner, repo, url.PathEscape(branch))
	if _, err := f.Call(ctx, http.MethodGet, path, nil, http.StatusOK); err != nil {
		if errors.Is(err, kernel.ErrNotFound) {
			return nil
		}
		return err
	}
	_, err := f.Call(ctx, http.MethodDelete, path, nil, http.StatusNoContent)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil
	}
	return err
}

// CopyBranch creates branch to on repo at branch from's head; nothing when
// from does not exist (Forgejo answers 404), and a branch to that exists
// is kept (Forgejo would answer 409).
func (f *Forgejo) CopyBranch(ctx context.Context, repo kernel.Repo, from, to string) error {
	if _, err := f.BranchHeadSHA(ctx, repo.Owner, repo.Name, to); !errors.Is(err, kernel.ErrNotFound) {
		return err
	}
	_, err := f.Call(ctx, http.MethodPost, fmt.Sprintf("/api/v1/repos/%s/%s/branches", repo.Owner, repo.Name),
		MustJSON(map[string]string{"new_branch_name": to, "old_branch_name": from}), http.StatusCreated)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil
	}
	return err
}

// CreateBranchAt creates branch on repo at ref, a commit, branch or tag.
func (f *Forgejo) CreateBranchAt(ctx context.Context, repo kernel.Repo, branch, ref string) error {
	_, err := f.Call(ctx, http.MethodPost, fmt.Sprintf("/api/v1/repos/%s/%s/branches", repo.Owner, repo.Name),
		MustJSON(map[string]string{"new_branch_name": branch, "old_ref_name": ref}), http.StatusCreated)
	return err
}

// BranchHeadSHA reads a branch's current head commit SHA: intake uses it to
// stamp a new task's base SHA to the default branch's head at intake time.
func (f *Forgejo) BranchHeadSHA(ctx context.Context, owner, repo, branch string) (string, error) {
	path := fmt.Sprintf("/api/v1/repos/%s/%s/branches/%s", owner, repo, url.PathEscape(branch))
	body, err := f.Call(ctx, http.MethodGet, path, nil, http.StatusOK)
	if err != nil {
		return "", err
	}
	var res struct {
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return "", fmt.Errorf("forgejo branch head %s/%s/%s: %w", owner, repo, branch, err)
	}
	return res.Commit.ID, nil
}

// RequiredApprovals is the number of approvals branch's protection asks
// of a merge, 0 when it asks none or the branch has no protection.
func (f *Forgejo) RequiredApprovals(ctx context.Context, repo kernel.Repo, branch string) (int, error) {
	body, err := f.Call(ctx, http.MethodGet, "/api/v1/repos/"+repo.String()+"/branches/"+url.PathEscape(branch), nil, http.StatusOK)
	if err != nil {
		return 0, err
	}
	var res struct {
		RequiredApprovals int `json:"required_approvals"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return 0, fmt.Errorf("forgejo branch %s %s: %w", repo, branch, err)
	}
	return res.RequiredApprovals, nil
}

// PullRequestRef is an opened or found pull request: enough for the
// workflow to record the number and URL, poll its head commit, and tell
// open, closed and merged apart.
type PullRequestRef struct {
	Number   int64
	Title    string
	URL      string
	Head     string
	HeadRepo string // "owner/name" of the repository holding Head
	HeadSHA  string
	State    string // "open" or "closed"
	Merged   bool
	Base     string // the branch it merges into
	MergedBy string // who merged it, when Merged
	// MergeCommit is the commit its merge made on the base, when Merged.
	MergeCommit string
	// MergedAt is when it merged, the zero time before.
	MergedAt time.Time
	// Mergeable is Forgejo's verdict that the head merges into the base
	// without conflict.
	Mergeable bool
	// MergeBase is the base commit Forgejo last merged the head against.
	MergeBase string
	Body      string
}

// WirePR is Forgejo's pull request JSON, as far as the factory reads it.
type WirePR struct {
	Number    int64     `json:"number"`
	Title     string    `json:"title"`
	HTMLURL   string    `json:"html_url"`
	State     string    `json:"state"`
	Merged    bool      `json:"merged"`
	Mergeable bool      `json:"mergeable"`
	MergeSHA  string    `json:"merge_commit_sha"`
	MergedAt  time.Time `json:"merged_at"`
	MergeBase string    `json:"merge_base"`
	Body      string    `json:"body"`
	Base      struct {
		Ref string `json:"ref"`
	} `json:"base"`
	MergedBy *struct {
		Login string `json:"login"`
	} `json:"merged_by"`
	Head struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
}

func (w WirePR) ref() PullRequestRef {
	ref := PullRequestRef{Number: w.Number, Title: w.Title, URL: w.HTMLURL, Head: w.Head.Ref, HeadRepo: w.Head.Repo.FullName, HeadSHA: w.Head.SHA,
		State: w.State, Merged: w.Merged, Mergeable: w.Mergeable, Base: w.Base.Ref, MergeCommit: w.MergeSHA, MergedAt: w.MergedAt, MergeBase: w.MergeBase, Body: w.Body}
	if w.MergedBy != nil {
		ref.MergedBy = w.MergedBy.Login
	}
	return ref
}

// CreatePullRequest opens a pull request from head into base. The workflow
// calls FindOpenPullRequestForBranch first so a retried OpenPullRequest
// activity reuses the existing PR instead of opening a second one for the
// same branch.
func (f *Forgejo) CreatePullRequest(ctx context.Context, owner, repo, head, base, title, body string) (PullRequestRef, error) {
	payload, err := json.Marshal(map[string]any{
		"head":  head,
		"base":  base,
		"title": title,
		"body":  body,
	})
	if err != nil {
		return PullRequestRef{}, err
	}
	path := fmt.Sprintf("/api/v1/repos/%s/%s/pulls", owner, repo)
	resBody, err := f.Call(ctx, http.MethodPost, path, payload, http.StatusCreated)
	if err != nil {
		return PullRequestRef{}, err
	}
	var res WirePR
	if err := json.Unmarshal(resBody, &res); err != nil {
		return PullRequestRef{}, fmt.Errorf("forgejo create pull request %s/%s %s: %w", owner, repo, head, err)
	}
	if res.Number == 0 {
		return PullRequestRef{}, fmt.Errorf("forgejo create pull request %s/%s %s: response carries no pull number", owner, repo, head)
	}
	return res.ref(), nil
}

// FindOpenPullRequestForBranch looks for an already-open pull request whose
// head is branch in headRepo (the idempotency key OpenPullRequest reuses
// across a retried or replayed attempt). A nil ref with a nil error means no
// open PR exists yet.
func (f *Forgejo) FindOpenPullRequestForBranch(ctx context.Context, owner, repo string, headRepo kernel.Repo, branch string) (*PullRequestRef, error) {
	open, err := f.OpenPullRequests(ctx, owner, repo)
	if err != nil {
		return nil, err
	}
	for _, pr := range open {
		if pr.Head == branch && pr.HeadRepo == headRepo.String() {
			return &pr, nil
		}
	}
	return nil, nil
}

// OpenPullRequests lists owner/repo's open pull requests.
func (f *Forgejo) OpenPullRequests(ctx context.Context, owner, repo string) ([]PullRequestRef, error) {
	all, err := GetPages[WirePR](ctx, f.Call, fmt.Sprintf("/api/v1/repos/%s/%s/pulls?state=open&", owner, repo))
	var out []PullRequestRef
	for _, pr := range all {
		out = append(out, pr.ref())
	}
	return out, err
}

// LastClosedPullRequestFrom is the pull request from branch on headRepo
// into owner/repo that closed last among poster's 50 closed last, or nil.
// (Forgejo 15's base and head lookup answers the oldest.)
func (f *Forgejo) LastClosedPullRequestFrom(ctx context.Context, owner, repo, poster string, headRepo kernel.Repo, branch string) (*PullRequestRef, error) {
	path := fmt.Sprintf("/api/v1/repos/%s/%s/pulls?state=closed&sort=recentclose&poster=%s&page=1&limit=50", owner, repo, url.QueryEscape(poster))
	body, err := f.Call(ctx, http.MethodGet, path, nil, http.StatusOK)
	if err != nil {
		return nil, err
	}
	var prs []WirePR
	if err := json.Unmarshal(body, &prs); err != nil {
		return nil, fmt.Errorf("forgejo closed pull requests of %s/%s: %w", owner, repo, err)
	}
	for _, pr := range prs {
		if pr.Head.Ref == branch && pr.Head.Repo.FullName == headRepo.String() {
			ref := pr.ref()
			return &ref, nil
		}
	}
	return nil, nil
}

// FindPullRequestByHead is owner/repo's pull request from branch on headRepo
// into base, whatever its state, or nil. Reconcile uses it while no number
// is recorded: a crash between opening the pull request and recording it
// leaves one the open list stops showing once the reviewer merges or closes
// it.
func (f *Forgejo) FindPullRequestByHead(ctx context.Context, owner, repo, base string, headRepo kernel.Repo, branch string) (*PullRequestRef, error) {
	path := fmt.Sprintf("/api/v1/repos/%s/%s/pulls/%s/%s:%s", owner, repo, url.PathEscape(base), headRepo.String(), branch)
	body, err := f.Call(ctx, http.MethodGet, path, nil, http.StatusOK)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var pr WirePR
	if err := json.Unmarshal(body, &pr); err != nil {
		return nil, fmt.Errorf("forgejo find pull request %s/%s %s: %w", owner, repo, branch, err)
	}
	ref := pr.ref()
	return &ref, nil
}

// CommitStatus is one check reported against a commit (most often a
// Forgejo Actions job): State is one of "pending", "success", "error",
// "failure", "warning" or, from Forgejo 16 on, "skipped" (a skipped job
// reported success before). Created is when Forgejo recorded it; a
// finished job's, when Forgejo learned the job ended.
type CommitStatus struct {
	State       string    `json:"status"`
	Context     string    `json:"context"`
	TargetURL   string    `json:"target_url"`
	Description string    `json:"description"`
	Created     time.Time `json:"created_at,omitzero"`
}

// CombinedStatus is a commit's aggregate state across every reported check.
type CombinedStatus struct {
	State    string
	Statuses []CommitStatus
}

// CombinedStatus reads sha's combined commit status: WaitChecks polls this
// (architecture 7: Forgejo Actions is the first verification gate).
func (f *Forgejo) CombinedStatus(ctx context.Context, owner, repo, sha string) (CombinedStatus, error) {
	path := fmt.Sprintf("/api/v1/repos/%s/%s/commits/%s/status", owner, repo, sha)
	body, err := f.Call(ctx, http.MethodGet, path, nil, http.StatusOK)
	if err != nil {
		return CombinedStatus{}, err
	}
	var res struct {
		State    string         `json:"state"`
		Statuses []CommitStatus `json:"statuses"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return CombinedStatus{}, fmt.Errorf("forgejo combined status %s/%s %s: %w", owner, repo, sha, err)
	}
	return CombinedStatus{State: res.State, Statuses: res.Statuses}, nil
}

// CreateCommitStatus reports one check result against a commit. The roller
// publishes its verdict this way (roadmap 297): the CI chain reads statuses,
// the currency every project's chain already speaks.
func (f *Forgejo) CreateCommitStatus(ctx context.Context, owner, repo, sha string, s CommitStatus) error {
	payload, err := json.Marshal(map[string]any{"state": s.State, "context": s.Context, "description": s.Description})
	if err != nil {
		return err
	}
	path := fmt.Sprintf("/api/v1/repos/%s/%s/statuses/%s", owner, repo, sha)
	_, err = f.Call(ctx, http.MethodPost, path, payload, http.StatusCreated)
	return err
}

// JobLog fetches the tail of a finished job's raw log, its last
// MaxForgejoAnswer bytes, where a failed step's error and the runner's
// own lines stand; a log cut there starts mid-line. Forgejo 15.0.9 has
// no /api/v1 route for it (its own swagger lists none, and the design's
// guessed GET /api/v1/repos/{owner}/{repo}/actions/jobs/{job_id}/logs
// 404s); the web route that serves it (routers/web/web.go: GET
// .../actions/runs/{run}/jobs/{job}/attempt/{attempt}/logs, actions.Logs)
// only recognizes a signed-in session — basic auth and a scoped token both
// 404 on it, though the same credentials 200 the equivalent API calls
// (verified live against a Forgejo 15.0.9 container: task-115-report.md).
// factoryd logs in as the bot user, already a write collaborator on every
// project repository (the registration's collaborator step), to reach it.
// targetURL is a commit status's target_url, e.g.
// "/sf/repo/actions/runs/7/jobs/0"; Forgejo redirects it to the run's
// latest attempt, which this follows before asking for that attempt's log.
// actions.Logs serves the log with http.ServeContent over a seekable
// reader (zstd-compressed in storage too), so a suffix Range asks for the
// tail alone.
//
// httpsJar wraps a cookiejar so every lookup and store believes the URL is
// https, regardless of the scheme actually dialed.
type httpsJar struct{ http.CookieJar }

func (j httpsJar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	v := *u
	v.Scheme = "https"
	j.CookieJar.SetCookies(&v, cookies)
}

func (j httpsJar) Cookies(u *url.URL) []*http.Cookie {
	v := *u
	v.Scheme = "https"
	return j.CookieJar.Cookies(&v)
}

func (f *Forgejo) JobLog(ctx context.Context, targetURL string) ([]byte, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, fmt.Errorf("forgejo job log %s: %w", targetURL, err)
	}
	base, err := url.Parse(f.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("forgejo job log %s: %w", targetURL, err)
	}
	client := &http.Client{
		Timeout: forgejoTimeout,
		// Production's ROOT_URL is https, so Forgejo marks the session
		// cookie Secure; cookiejar withholds a Secure cookie from a plain
		// http request, and BaseURL is always http (the in-cluster
		// address). httpsJar makes every jar lookup believe it is https,
		// so the cookie set at login is the one sent back.
		Jar: httpsJar{jar},
		// Forgejo's job page redirects to its attempt with an absolute URL
		// built from its own ROOT_URL, which is PublicURL's host, not
		// BaseURL's (the Forgejo struct's own split): left alone, the
		// client would leave the in-cluster address for the human-facing
		// one. Every redirect is rewritten back onto BaseURL.
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return fmt.Errorf("stopped after %d redirects", len(via))
			}
			req.URL.Scheme, req.URL.Host = base.Scheme, base.Host
			return nil
		},
	}

	login, err := http.NewRequestWithContext(ctx, http.MethodPost, f.BaseURL+"/user/login",
		strings.NewReader(url.Values{"user_name": {f.BotUser}, "password": {f.BotPassword}}.Encode()))
	if err != nil {
		return nil, err
	}
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := client.Do(login)
	if err != nil {
		return nil, fmt.Errorf("forgejo job log %s: login: %w", targetURL, err)
	}
	_ = res.Body.Close()
	if res.Request.URL.Path == "/user/login" {
		return nil, fmt.Errorf("forgejo job log %s: login refused", targetURL)
	}

	viewReq, err := http.NewRequestWithContext(ctx, http.MethodGet, f.BaseURL+targetURL, nil)
	if err != nil {
		return nil, err
	}
	view, err := client.Do(viewReq)
	if err != nil {
		return nil, fmt.Errorf("forgejo job log %s: %w", targetURL, err)
	}
	_ = view.Body.Close()

	logsReq, err := http.NewRequestWithContext(ctx, http.MethodGet, view.Request.URL.String()+"/logs", nil)
	if err != nil {
		return nil, err
	}
	logsReq.Header.Set("Range", fmt.Sprintf("bytes=-%d", MaxForgejoAnswer))
	res, err = client.Do(logsReq)
	if err != nil {
		return nil, fmt.Errorf("forgejo job log %s: %w", targetURL, err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, MaxForgejoAnswer+1))
	if err != nil {
		return nil, fmt.Errorf("forgejo job log %s: %w", targetURL, err)
	}
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusPartialContent {
		return nil, fmt.Errorf("forgejo job log %s: status %d", targetURL, res.StatusCode)
	}
	if len(body) > MaxForgejoAnswer {
		// the Range went unheeded: the body is the log's head
		return nil, fmt.Errorf("forgejo job log %s: %w", targetURL, ErrAnswerTooLong)
	}
	return body, nil
}

// WorkflowTreeEntries maps each workflow directory among commit's
// top-level tree entries, in any case, to the path and object id of every
// entry naming it; an absent directory has no key. The tree that holds
// the rule program gives the path, mode and object id of its own entries
// instead, the program's left out (kernel.IsRuleProgram). Two commits whose
// value for a workflow directory differs changed something under it,
// renames, deletions and case variants included,
// however large the diff.
func (f *Forgejo) WorkflowTreeEntries(ctx context.Context, owner, repo, commit string) (map[string]string, error) {
	tree, err := f.treeEntries(ctx, owner, repo, commit, false)
	if err != nil {
		return nil, err
	}
	entries := map[string]string{}
	for _, e := range tree {
		dir, ok := kernel.WorkflowDir(e.Path)
		if !ok {
			continue
		}
		if !kernel.HoldsRuleProgram(e.Path, e.Type) {
			entries[dir] += e.Path + " " + e.SHA + "\n"
			continue
		}
		inner, err := f.treeEntries(ctx, owner, repo, e.SHA, false)
		if err != nil {
			return nil, err
		}
		for _, c := range inner {
			if !kernel.IsRuleProgram(e.Path, c.Path, c.Type) {
				entries[dir] += e.Path + "/" + c.Path + " " + c.Mode + " " + c.SHA + "\n"
			}
		}
	}
	return entries, nil
}

// TreeEntry is one entry of a git tree as Forgejo lists it: a blob, a
// tree, or a submodule's commit.
type TreeEntry struct {
	Path string `json:"path"`
	Mode string `json:"mode"`
	Type string `json:"type"`
	SHA  string `json:"sha"`
}

// TreeEntries is every entry of commit's tree in owner/repo, the entries
// of its directories included.
func (f *Forgejo) TreeEntries(ctx context.Context, owner, repo, commit string) ([]TreeEntry, error) {
	return f.treeEntries(ctx, owner, repo, commit, true)
}

// treeEntries lists commit's tree, its subtrees too when recursive. The
// listing is paged by total_count; Forgejo's truncated flag only says the
// tree exceeds one page, whichever page it is on. Pages that end short of
// total_count are an error.
func (f *Forgejo) treeEntries(ctx context.Context, owner, repo, commit string, recursive bool) ([]TreeEntry, error) {
	var all []TreeEntry
	for page := 1; ; page++ {
		path := fmt.Sprintf("/api/v1/repos/%s/%s/git/trees/%s?page=%d", owner, repo, url.PathEscape(commit), page)
		if recursive {
			path += "&recursive=true"
		}
		body, err := f.Call(ctx, http.MethodGet, path, nil, http.StatusOK)
		if err != nil {
			return nil, err
		}
		var res struct {
			TotalCount int         `json:"total_count"`
			Tree       []TreeEntry `json:"tree"`
		}
		if err := json.Unmarshal(body, &res); err != nil {
			return nil, fmt.Errorf("forgejo tree %s/%s %s: %w", owner, repo, commit, err)
		}
		all = append(all, res.Tree...)
		if len(all) >= res.TotalCount {
			return all, nil
		}
		if len(res.Tree) == 0 {
			return nil, fmt.Errorf("forgejo tree %s/%s %s: %w at %d of %d entries", owner, repo, commit, ErrTreeCut, len(all), res.TotalCount)
		}
	}
}

// ErrTreeCut is a tree listing whose pages ended before its total count.
var ErrTreeCut = errors.New("the tree's pages ended")

// MergeBase is the merge base of owner/repo's branch into and commit, a commit of
// the fork of owner/repo that headOwner holds, read by sha: Forgejo's
// compare lists the commits commit has that into lacks, the parents they
// name outside the list all lie at or behind the merge base, and the
// merge base is the one of them each other one reaches, which must be on
// into. Forgejo 17's compare answer names no merge base.
func (f *Forgejo) MergeBase(ctx context.Context, owner, repo, into, headOwner, commit string) (string, error) {
	body, err := f.Call(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%s/%s/compare/%s...%s:%s?verification=false&files=false",
		owner, repo, url.PathEscape(into), url.PathEscape(headOwner), url.PathEscape(commit)), nil, http.StatusOK)
	if err != nil {
		return "", err
	}
	var res struct {
		Total   int `json:"total_commits"`
		Commits []struct {
			SHA     string `json:"sha"`
			Parents []struct {
				SHA string `json:"sha"`
			} `json:"parents"`
		} `json:"commits"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return "", fmt.Errorf("forgejo compare of %s with %s/%s's %s: %w", commit, owner, repo, into, err)
	}
	if len(res.Commits) != res.Total {
		return "", fmt.Errorf("%w: forgejo's compare of %s with %s/%s's %s lists %d of its %d commits", ErrNoMergeBase, commit, owner, repo, into, len(res.Commits), res.Total)
	}
	// a head into already holds is its own merge base
	base := commit
	listed := map[string]bool{}
	for _, c := range res.Commits {
		listed[c.SHA] = true
	}
	var outside []string
	for _, c := range res.Commits {
		for _, p := range c.Parents {
			if !listed[p.SHA] && !slices.Contains(outside, p.SHA) {
				outside = append(outside, p.SHA)
			}
		}
	}
	if res.Total > 0 {
		if len(outside) == 0 {
			return "", fmt.Errorf("%w: no commit of %s/%s's %s is an ancestor of %s", ErrNoMergeBase, owner, repo, into, commit)
		}
		base = outside[0]
		for _, p := range outside[1:] {
			behind, err := f.Reaches(ctx, owner, repo, p, base)
			if err != nil {
				return "", err
			}
			if behind {
				base = p
			}
		}
	}
	held, err := f.Reaches(ctx, owner, repo, into, base)
	if err != nil {
		return "", err
	}
	if !held {
		return "", fmt.Errorf("%w: %s, found for %s, is not on %s/%s's %s", ErrNoMergeBase, base, commit, owner, repo, into)
	}
	return base, nil
}

// ErrNoMergeBase is a compare from which no merge base can be told.
var ErrNoMergeBase = errors.New("no merge base")

// reaches reports whether ancestor is head or one of its ancestors in
// owner/repo: head lacks none of ancestor's commits.
func (f *Forgejo) Reaches(ctx context.Context, owner, repo, head, ancestor string) (bool, error) {
	body, err := f.Call(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%s/%s/commits?%s", owner, repo,
		commitsQuery(ancestor, head, url.Values{"limit": {"1"}})), nil, http.StatusOK)
	if err != nil {
		return false, err
	}
	var commits []struct{}
	if err := json.Unmarshal(body, &commits); err != nil {
		return false, fmt.Errorf("forgejo commits of %s past %s: %w", ancestor, head, err)
	}
	return len(commits) == 0, nil
}

// ClosePullRequest closes pull request number without merging it.
func (f *Forgejo) ClosePullRequest(ctx context.Context, owner, repo string, number int64) error {
	payload, err := json.Marshal(map[string]any{"state": "closed"})
	if err != nil {
		return err
	}
	_, err = f.Call(ctx, http.MethodPatch, fmt.Sprintf("/api/v1/repos/%s/%s/pulls/%d", owner, repo, number), payload, http.StatusCreated)
	return err
}

// ReopenPullRequest reopens closed pull request number.
func (f *Forgejo) ReopenPullRequest(ctx context.Context, owner, repo string, number int64) error {
	_, err := f.Call(ctx, http.MethodPatch, fmt.Sprintf("/api/v1/repos/%s/%s/pulls/%d", owner, repo, number), MustJSON(map[string]string{"state": "open"}), http.StatusCreated)
	return err
}

// EditPullRequestBody sets pull request number's description.
func (f *Forgejo) EditPullRequestBody(ctx context.Context, owner, repo string, number int64, body string) error {
	_, err := f.Call(ctx, http.MethodPatch, fmt.Sprintf("/api/v1/repos/%s/%s/pulls/%d", owner, repo, number), MustJSON(map[string]string{"body": body}), http.StatusCreated)
	return err
}

// EditIssue sets issue number's title and body as the bot.
func (f *Forgejo) EditIssue(ctx context.Context, owner, repo string, number int64, title, body string) error {
	_, err := f.Call(ctx, http.MethodPatch, fmt.Sprintf("/api/v1/repos/%s/%s/issues/%d", owner, repo, number), MustJSON(map[string]string{"title": title, "body": body}), http.StatusCreated)
	return err
}

// CloseIssue closes issue number as the bot.
func (f *Forgejo) CloseIssue(ctx context.Context, owner, repo string, number int64) error {
	payload, err := json.Marshal(map[string]any{"state": "closed"})
	if err != nil {
		return err
	}
	_, err = f.Call(ctx, http.MethodPatch, fmt.Sprintf("/api/v1/repos/%s/%s/issues/%d", owner, repo, number), payload, http.StatusCreated)
	return err
}

// ReopenIssue opens issue number again as the bot.
func (f *Forgejo) ReopenIssue(ctx context.Context, owner, repo string, number int64) error {
	_, err := f.Call(ctx, http.MethodPatch, fmt.Sprintf("/api/v1/repos/%s/%s/issues/%d", owner, repo, number), MustJSON(map[string]string{"state": "open"}), http.StatusCreated)
	return err
}

// CreateIssueComment posts a comment on an issue: the workflow uses it to
// record why a task's attempts were exhausted or it otherwise failed, on
// the same issue task 42 filed at intake.
func (f *Forgejo) CreateIssueComment(ctx context.Context, owner, repo string, issueNumber int64, body string) (int64, error) {
	payload, err := json.Marshal(map[string]any{"body": body})
	if err != nil {
		return 0, err
	}
	path := fmt.Sprintf("/api/v1/repos/%s/%s/issues/%d/comments", owner, repo, issueNumber)
	res, err := f.Call(ctx, http.MethodPost, path, payload, http.StatusCreated)
	if err != nil {
		return 0, err
	}
	var c struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(res, &c); err != nil {
		return 0, fmt.Errorf("forgejo comment on %s/%s#%d: %w", owner, repo, issueNumber, err)
	}
	return c.ID, nil
}

// CommentMarked posts body on issue issueNumber with mark, the id of the
// event it tells, in a hidden last line, and answers the comment's id. The
// bot's comment that carries mark already is that comment: an attempt that
// died before it recorded the id posted it. Mark "" posts always.
func (f *Forgejo) CommentMarked(ctx context.Context, owner, repo string, issueNumber int64, body, mark string) (int64, error) {
	if mark == "" {
		return f.CreateIssueComment(ctx, owner, repo, issueNumber, body)
	}
	body = Marked(body, mark)
	have, err := f.ListIssueComments(ctx, owner, repo, issueNumber)
	if err != nil {
		return 0, err
	}
	for _, c := range have {
		if c.Author == f.BotUser && strings.HasSuffix(c.Body, Marked("", mark)) {
			return c.ID, nil
		}
	}
	return f.CreateIssueComment(ctx, owner, repo, issueNumber, body)
}

// Marked is body with mark in the hidden last line CommentMarked reads.
func Marked(body, mark string) string { return body + "\n\n<!-- factoryd " + mark + " -->" }

// IssueComment is a comment on an issue or pull request as Forgejo lists
// it.
type IssueComment struct {
	ID        int64     `json:"id"`
	Author    string    `json:"-"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
	User      struct {
		UserName string `json:"login"`
	} `json:"user"`
	Assets []IssueAsset `json:"assets"`
}

// IssueAsset is a file attached to an issue or a comment.
type IssueAsset struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
	UUID string `json:"uuid"`
}

// IssueAssets are the files attached to issue number itself, its comments'
// left out.
func (f *Forgejo) IssueAssets(ctx context.Context, owner, repo string, number int64) ([]IssueAsset, error) {
	body, err := f.Call(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%s/%s/issues/%d", owner, repo, number), nil, http.StatusOK)
	if err != nil {
		return nil, err
	}
	var res struct {
		Assets []IssueAsset `json:"assets"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, fmt.Errorf("forgejo issue %s/%s #%d: %w", owner, repo, number, err)
	}
	return res.Assets, nil
}

// Attachment is the bytes of attachment uuid, at most limit: Forgejo's
// download route, which takes the API's credentials. A larger one is
// ErrAnswerTooLong.
func (f *Forgejo) Attachment(ctx context.Context, uuid string, limit int) ([]byte, error) {
	return f.doLimit(ctx, http.MethodGet, "/attachments/"+url.PathEscape(uuid), nil, http.StatusOK, f.callAuth(), limit, forgejoTimeout)
}

// CommentOnce posts body on issue number unless a comment of exactly that
// body is there: a step retried after a failed post posts it then, and
// never twice.
func (f *Forgejo) CommentOnce(ctx context.Context, owner, repo string, number int64, body string) error {
	return f.CommentTimes(ctx, owner, repo, number, body, 1)
}

// CommentTimes posts body on issue number unless times comments of exactly
// that body are there: the comment of the times-th event that says the
// same words, posted then and never twice.
func (f *Forgejo) CommentTimes(ctx context.Context, owner, repo string, number int64, body string, times int) error {
	have, err := f.ListIssueComments(ctx, owner, repo, number)
	if err != nil {
		return err
	}
	said := 0
	for _, c := range have {
		if c.Body == body {
			said++
		}
	}
	if said >= times {
		return nil
	}
	_, err = f.CreateIssueComment(ctx, owner, repo, number, body)
	return err
}

// ListIssueComments lists every comment on issue or pull request number,
// oldest first. Forgejo does not page this list: one request holds all.
func (f *Forgejo) ListIssueComments(ctx context.Context, owner, repo string, number int64) ([]IssueComment, error) {
	body, err := f.doLimit(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%s/%s/issues/%d/comments", owner, repo, number), nil, http.StatusOK, f.callAuth(), maxIssueComments, forgejoTimeout)
	if err != nil {
		return nil, err
	}
	var out []IssueComment
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("forgejo comments on %s/%s#%d: %w", owner, repo, number, err)
	}
	for i := range out {
		out[i].Author = out[i].User.UserName
	}
	return out, nil
}

// PullRequestState reads pull request number: open, closed or merged, and
// its head commit.
func (f *Forgejo) PullRequestState(ctx context.Context, owner, repo string, number int64) (PullRequestRef, error) {
	return pullRequestState(ctx, f.Call, owner, repo, number)
}

// PullRequestStateAs is PullRequestState as token's user.
func (f *Forgejo) PullRequestStateAs(ctx context.Context, token, owner, repo string, number int64) (PullRequestRef, error) {
	return pullRequestState(ctx, f.TokenCall(token), owner, repo, number)
}

func pullRequestState(ctx context.Context, call func(context.Context, string, string, []byte, int) ([]byte, error), owner, repo string, number int64) (PullRequestRef, error) {
	body, err := call(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%s/%s/pulls/%d", owner, repo, number), nil, http.StatusOK)
	if err != nil {
		return PullRequestRef{}, err
	}
	var res WirePR
	if err := json.Unmarshal(body, &res); err != nil {
		return PullRequestRef{}, fmt.Errorf("forgejo pull request %s/%s #%d: %w", owner, repo, number, err)
	}
	return res.ref(), nil
}

// IssueClosed reports whether issue number is closed.
func (f *Forgejo) IssueClosed(ctx context.Context, owner, repo string, number int64) (bool, error) {
	body, err := f.Call(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%s/%s/issues/%d", owner, repo, number), nil, http.StatusOK)
	if err != nil {
		return false, err
	}
	var res struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return false, fmt.Errorf("forgejo issue %s/%s #%d: %w", owner, repo, number, err)
	}
	return res.State == "closed", nil
}

// Issue is issue or pull request number of owner/repo: its title and
// state, ok false when there is none.
func (f *Forgejo) Issue(ctx context.Context, owner, repo string, number int64) (title, state string, ok bool, err error) {
	body, err := f.Call(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%s/%s/issues/%d", owner, repo, number), nil, http.StatusOK)
	if errors.Is(err, kernel.ErrNotFound) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	var res struct{ Title, State string }
	if err := json.Unmarshal(body, &res); err != nil {
		return "", "", false, fmt.Errorf("forgejo issue %s/%s #%d: %w", owner, repo, number, err)
	}
	return res.Title, res.State, true, nil
}

// ErrNoCloser is a closed issue whose timeline names no one who closed it.
var ErrNoCloser = errors.New("closed with no close event on its timeline")

// IssueClosedBy is the user who closed issue number, "" while it is open,
// and when: the last close event on its timeline, who a webhook's sender
// would have been. A closed issue with no close event is ErrNoCloser
// rather than a closer to trust.
func (f *Forgejo) IssueClosedBy(ctx context.Context, owner, repo string, number int64) (string, time.Time, error) {
	closed, err := f.IssueClosed(ctx, owner, repo, number)
	if err != nil || !closed {
		return "", time.Time{}, err
	}
	events, err := GetPages[struct {
		Type      string    `json:"type"`
		CreatedAt time.Time `json:"created_at"`
		User      struct {
			UserName string `json:"login"`
		} `json:"user"`
	}](ctx, f.Call, fmt.Sprintf("/api/v1/repos/%s/%s/issues/%d/timeline?", owner, repo, number))
	if err != nil {
		return "", time.Time{}, err
	}
	closer, at := "", time.Time{}
	for _, e := range events {
		if e.Type == "close" {
			closer, at = e.User.UserName, e.CreatedAt
		}
	}
	if closer == "" {
		return "", time.Time{}, fmt.Errorf("forgejo issue %s/%s#%d: %w", owner, repo, number, ErrNoCloser)
	}
	return closer, at, nil
}

// LabelAdder is the user of the latest entry on issue number's timeline
// that added one of labels, skip's aside (the bot, whose state/* mirror is
// most of them); "" when none did. Forgejo's entry of type label carries
// body "1" for an addition and "" for a removal.
func (f *Forgejo) LabelAdder(ctx context.Context, owner, repo string, number int64, labels []string, skip string) (string, error) {
	events, err := GetPages[struct {
		Type string `json:"type"`
		User struct {
			UserName string `json:"login"`
		} `json:"user"`
		Label *struct {
			Name string `json:"name"`
		} `json:"label"`
		Body string `json:"body"`
	}](ctx, f.Call, fmt.Sprintf("/api/v1/repos/%s/%s/issues/%d/timeline?", owner, repo, number))
	if err != nil {
		return "", err
	}
	adder := ""
	for _, e := range events {
		if e.Type == "label" && e.Body == "1" && e.Label != nil && slices.Contains(labels, e.Label.Name) && e.User.UserName != skip {
			adder = e.User.UserName
		}
	}
	return adder, nil
}

// OpenIssues lists owner/repo's open issues, not pull requests.
func (f *Forgejo) OpenIssues(ctx context.Context, owner, repo string) ([]WebhookIssue, error) {
	return GetPages[WebhookIssue](ctx, f.Call, fmt.Sprintf("/api/v1/repos/%s/%s/issues?state=open&type=issues&", owner, repo))
}

// OpenPulls lists owner/repo's open pull requests as issues.
func (f *Forgejo) OpenPulls(ctx context.Context, owner, repo string) ([]WebhookIssue, error) {
	return GetPages[WebhookIssue](ctx, f.Call, fmt.Sprintf("/api/v1/repos/%s/%s/issues?state=open&type=pulls&", owner, repo))
}

// SearchPages bounds SearchOpenIssues: the exact-title issues are the
// newest few, so the first pages hold them.
const SearchPages = 2

// SearchOpenIssues lists the open issues of owner/repo that the bot filed
// and whose title or body matches q, the first SearchPages pages of them;
// more says the pages ran out first. Forgejo's search is loose, so the
// caller keeps the exact titles.
func (f *Forgejo) SearchOpenIssues(ctx context.Context, owner, repo, q string) (issues []WebhookIssue, more bool, err error) {
	return GetPagesUpTo[WebhookIssue](ctx, f.Call, fmt.Sprintf("/api/v1/repos/%s/%s/issues?state=open&type=issues&created_by=%s&q=%s&",
		owner, repo, url.QueryEscape(f.BotUser), url.QueryEscape(q)), SearchPages)
}

// Issues lists owner/repo's issues, open and closed alike, not pull
// requests: an idempotent filing searching for its marker must find the
// issue it filed even after something closed it.
func (f *Forgejo) Issues(ctx context.Context, owner, repo string) ([]WebhookIssue, error) {
	return GetPages[WebhookIssue](ctx, f.Call, fmt.Sprintf("/api/v1/repos/%s/%s/issues?state=all&type=issues&", owner, repo))
}

// DefaultBranchHeadSHA is the head of owner/repo's default branch, the base
// every agent task is stamped with at intake; branch is the default branch
// when the caller already knows it (a webhook payload), else it is read.
func (f *Forgejo) DefaultBranchHeadSHA(ctx context.Context, owner, repo, branch string) (string, error) {
	if branch == "" {
		var err error
		if branch, err = f.RepoDefaultBranch(ctx, owner, repo); err != nil {
			return "", err
		}
	}
	return f.BranchHeadSHA(ctx, owner, repo, branch)
}

// RepoDefaultBranch reads a repository's default branch name. A defensive
// fallback for when a webhook payload's own repository.default_branch field
// is empty (the payload shape is reconstructed, not documented upstream).
func (f *Forgejo) RepoDefaultBranch(ctx context.Context, owner, repo string) (string, error) {
	path := fmt.Sprintf("/api/v1/repos/%s/%s", owner, repo)
	body, err := f.Call(ctx, http.MethodGet, path, nil, http.StatusOK)
	if err != nil {
		return "", err
	}
	var res struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return "", fmt.Errorf("forgejo repo default branch %s/%s: %w", owner, repo, err)
	}
	return res.DefaultBranch, nil
}

// PRFile is a file a pull request changes: its name, its old name on a
// rename or copy, and its lines added and deleted.
// PRCommit is one commit of a pull request: its sha, its message and its
// author, by the forge's login when the forge knows the account.
type PRCommit struct {
	SHA    string `json:"sha"`
	Commit struct {
		Message string `json:"message"`
		Author  struct {
			Name string `json:"name"`
		} `json:"author"`
	} `json:"commit"`
	Account *struct {
		Login string `json:"login"`
	} `json:"author"`
}

// Author is the commit's author as a line names it: the login, else the
// name its commit carries.
func (c PRCommit) Author() string {
	if c.Account != nil && c.Account.Login != "" {
		return c.Account.Login
	}
	return c.Commit.Author.Name
}

// PullCommits are the commits of pull request number, as the forge lists
// them.
func (f *Forgejo) PullCommits(ctx context.Context, owner, repo string, number int64) ([]PRCommit, error) {
	return GetPages[PRCommit](ctx, f.Call, fmt.Sprintf("/api/v1/repos/%s/%s/pulls/%d/commits?verification=false&files=false&", owner, repo, number))
}

type PRFile struct {
	Filename         string `json:"filename"`
	PreviousFilename string `json:"previous_filename"`
	Additions        int    `json:"additions"`
	Deletions        int    `json:"deletions"`
}

// PullRequestFiles lists the files pull request number changes, every
// page. (The compare API's file list carries no previous name.)
func (f *Forgejo) PullRequestFiles(ctx context.Context, owner, repo string, number int64) ([]PRFile, error) {
	return GetPages[PRFile](ctx, f.Call, fmt.Sprintf("/api/v1/repos/%s/%s/pulls/%d/files?", owner, repo, number))
}

// diffCut opens the note PullRequestDiff appends to a diff it cut.
const diffCut = "\n… (diff cut at "

// PullRequestDiff is pull request number's unified diff, at most max bytes
// and at most the 1 MiB read (the rest cut, and said so).
func (f *Forgejo) PullRequestDiff(ctx context.Context, owner, repo string, number int64, max int) (string, error) {
	body, err := f.Call(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%s/%s/pulls/%d.diff", owner, repo, number), nil, http.StatusOK)
	if errors.Is(err, ErrAnswerTooLong) {
		n := min(max, len(body))
		return string(body[:n]) + diffCut + fmt.Sprintf("%d bytes of more than 1 MiB)", n), nil
	}
	if err != nil {
		return "", err
	}
	if len(body) > max {
		return string(body[:max]) + diffCut + fmt.Sprintf("%d of %d bytes)", max, len(body)), nil
	}
	return string(body), nil
}

// MaxDiffRead bounds the diff PullRequestFileDiffs reads, and what one
// review reads of a feature's cards together: factoryd's memory sets it,
// as a review and an audit beside it hold a few times their diff.
const MaxDiffRead = 8 << 20

// diffReadTimeout bounds the diff read inside the policy gate's two
// minutes (taskflow.FinishOptions).
const diffReadTimeout = time.Minute

// ErrDiffTooLong is a diff past MaxDiffRead, which no gate reads: each one
// turns it into its outcome for a person, never an error a retry repeats.
var ErrDiffTooLong = fmt.Errorf("the diff is longer than %d MiB, the most factoryd reads: review the change yourself, or replan the card", MaxDiffRead>>20)

// PullRequestFileDiffs is pull request number's unified diff, whole, split
// per file; ErrDiffTooLong past MaxDiffRead.
func (f *Forgejo) PullRequestFileDiffs(ctx context.Context, owner, repo string, number int64) ([]FileDiff, error) {
	body, err := f.doLimit(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%s/%s/pulls/%d.diff", owner, repo, number), nil, http.StatusOK, f.callAuth(), MaxDiffRead, diffReadTimeout)
	if errors.Is(err, ErrAnswerTooLong) {
		return nil, ErrDiffTooLong
	}
	if err != nil {
		return nil, err
	}
	return SplitDiff(string(body)), nil
}

// MergePullRequest merges pull request number as factory-merge with token,
// only while its head is still head: a head that moved after the gates is
// refused. Forgejo refuses the merge (ErrRefused, 405) without the
// approval of a human on main's approvals whitelist, where main requires
// one (every repository on the merge rule human).
func (f *Forgejo) MergePullRequest(ctx context.Context, token, owner, repo string, number int64, head string, a Attribution, subject string) error {
	return mergePullRequest(ctx, f.TokenCall(token), owner, repo, number, head, a, subject)
}

// MergePullRequestAsBot is MergePullRequest as the bot, the merge of the
// pull requests factoryd opens and judges itself (the imager's pins).
func (f *Forgejo) MergePullRequestAsBot(ctx context.Context, owner, repo string, number int64, head string, a Attribution, subject string) error {
	return mergePullRequest(ctx, f.Call, owner, repo, number, head, a, subject)
}

func mergePullRequest(ctx context.Context, call func(context.Context, string, string, []byte, int) ([]byte, error), owner, repo string, number int64, head string, a Attribution, subject string) error {
	payload, err := json.Marshal(map[string]any{"Do": "merge", "head_commit_id": head, "MergeMessageField": a.Message(subject)})
	if err != nil {
		return err
	}
	_, err = call(ctx, http.MethodPost, fmt.Sprintf("/api/v1/repos/%s/%s/pulls/%d/merge", owner, repo, number), payload, http.StatusOK)
	// do retries a 409 as transient; on merge it is a conflict or a head
	// that moved, which no retry fixes
	if err != nil && !errors.Is(err, kube.ErrRefused) && strings.Contains(err.Error(), ": status 409: ") {
		return fmt.Errorf("%w: %v", kube.ErrRefused, err)
	}
	return err
}

// ApprovePullRequest submits an APPROVED review of pull request number at
// head, body its text, as token's user.
func (f *Forgejo) ApprovePullRequest(ctx context.Context, token, owner, repo string, number int64, head, body string) error {
	payload, err := json.Marshal(map[string]string{"event": "APPROVED", "commit_id": head, "body": body})
	if err != nil {
		return err
	}
	_, err = f.TokenCall(token)(ctx, http.MethodPost, fmt.Sprintf("/api/v1/repos/%s/%s/pulls/%d/reviews", owner, repo, number), payload, http.StatusOK)
	return err
}

// ErrUpdateConflict is an update of a pull request's branch whose base
// conflicts with it.
var ErrUpdateConflict = errors.New("the branch conflicts with its base")

// UpdatePullRequest merges the base into pull request number's head
// branch as f's user, who must own the fork the branch is on (Forgejo's
// repoUpdatePullRequest, style merge); a conflict answers 409, which do
// takes for transient.
func (f *Forgejo) UpdatePullRequest(ctx context.Context, owner, repo string, number int64) error {
	_, err := f.Call(ctx, http.MethodPost, fmt.Sprintf("/api/v1/repos/%s/%s/pulls/%d/update?style=merge", owner, repo, number), nil, http.StatusOK)
	if err != nil && strings.Contains(err.Error(), ": status 409: ") {
		return fmt.Errorf("%w: %v", ErrUpdateConflict, err)
	}
	return err
}

// SyncFork fast-forwards fork's default branch to its upstream's head.
// Forgejo 15 reports an up-to-date fork as not allowed and answers its
// sync 400, so the state is read first.
func (f *Forgejo) SyncFork(ctx context.Context, fork kernel.Repo) error {
	path := fmt.Sprintf("/api/v1/repos/%s/%s/sync_fork", fork.Owner, fork.Name)
	body, err := f.Call(ctx, http.MethodGet, path, nil, http.StatusOK)
	if err != nil {
		return err
	}
	var st struct {
		Allowed bool `json:"allowed"`
		Behind  int  `json:"commits_behind"`
	}
	if err := json.Unmarshal(body, &st); err != nil {
		return fmt.Errorf("forgejo sync_fork %s: %w", fork, err)
	}
	if st.Behind == 0 {
		return nil
	}
	if !st.Allowed {
		return fmt.Errorf("forgejo: %s is %d commits behind its upstream and cannot be synced", fork, st.Behind)
	}
	_, err = f.Call(ctx, http.MethodPost, path, nil, http.StatusNoContent)
	return err
}

// maxFileRead bounds the contents answer FileContent reads, which holds
// the file in base64, four bytes for three: a file of up to 6 MiB, which
// fits the largest file a routine edits (the CNPG operator's manifest of
// 1.3 MB in the infra repository).
const maxFileRead = 8 << 20

// FileContent reads path at ref with its blob sha, which a change of the
// file must name. Forgejo answers a directory, and any path of a repository
// without a commit, with a list: no file there, ErrNotFound.
func (f *Forgejo) FileContent(ctx context.Context, owner, repo, ref, path string) (content []byte, blob string, err error) {
	body, err := f.doLimit(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%s/%s/contents/%s?ref=%s", owner, repo, path, url.QueryEscape(ref)), nil, http.StatusOK,
		f.callAuth(), maxFileRead, forgejoTimeout)
	if err != nil {
		return nil, "", err
	}
	if trimmed := bytes.TrimSpace(body); len(trimmed) > 0 && trimmed[0] == '[' {
		return nil, "", fmt.Errorf("forgejo contents %s: a directory or an empty repository, no file: %w", path, kernel.ErrNotFound)
	}
	var res struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
		SHA      string `json:"sha"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, "", fmt.Errorf("forgejo contents %s: %w", path, err)
	}
	if res.Encoding != "base64" {
		return nil, "", fmt.Errorf("forgejo contents %s: encoding %q", path, res.Encoding)
	}
	content, err = base64.StdEncoding.DecodeString(res.Content)
	return content, res.SHA, err
}

// DirEntry is one entry of a folder: its name, and Dir for a folder.
type DirEntry struct {
	Name string
	Dir  bool
}

// DirEntries lists the folder path at ref, "" for the repository's root.
// A path that is no folder there is ErrNotFound.
func (f *Forgejo) DirEntries(ctx context.Context, owner, repo, ref, path string) ([]DirEntry, error) {
	body, err := f.Call(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%s/%s/contents/%s?ref=%s", owner, repo, (&url.URL{Path: path}).EscapedPath(), url.QueryEscape(ref)), nil, http.StatusOK)
	if err != nil {
		return nil, err
	}
	if trimmed := bytes.TrimSpace(body); len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, fmt.Errorf("forgejo contents %s: a file, no folder: %w", path, kernel.ErrNotFound)
	}
	var list []struct {
		Name string `json:"name"`
		Type string `json:"type"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, fmt.Errorf("forgejo contents %s: %w", path, err)
	}
	out := make([]DirEntry, len(list))
	for i, e := range list {
		out[i] = DirEntry{Name: e.Name, Dir: e.Type == "dir"}
	}
	return out, nil
}

// FileChange replaces one file's content; Blob is the sha it replaces,
// "" for a file it creates. Delete deletes the file instead.
type FileChange struct {
	Path    string
	Content []byte
	Blob    string
	Delete  bool
}

// Attribution names who a commit the factory writes is for (roadmap 41):
// the factory role that wrote it, the task and the session it was made
// in, the human behind it (the task's issue author, or the human whose
// action wrote it) and a merge's approver.
type Attribution struct {
	Role, Task, Session, Human, Approver string
}

// Message is subject with a's git trailers, one for each name given: the
// message of every commit the factory writes.
func (a Attribution) Message(subject string) string {
	msg, sep := subject+"\n", "\n"
	for _, t := range [][2]string{{"Factory-Role", a.Role}, {"Factory-Task", a.Task}, {"Factory-Session", a.Session}, {"Requested-by", a.Human}, {"Approved-by", a.Approver}} {
		if t[1] != "" {
			msg, sep = msg+sep+t[0]+": "+t[1]+"\n", ""
		}
	}
	return msg
}

// CommitFiles writes changes as one commit on branch, or on newBranch
// created from branch when newBranch is set, as the bot, and returns the
// commit's sha.
func (f *Forgejo) CommitFiles(ctx context.Context, owner, repo, branch, newBranch string, a Attribution, subject string, changes []FileChange) (string, error) {
	files := make([]map[string]string, 0, len(changes))
	for _, c := range changes {
		op := "update"
		switch {
		case c.Delete:
			op = "delete"
		case c.Blob == "":
			op = "create"
		}
		files = append(files, map[string]string{"operation": op, "path": c.Path, "sha": c.Blob,
			"content": base64.StdEncoding.EncodeToString(c.Content)})
	}
	req := map[string]any{"branch": branch, "message": a.Message(subject), "files": files}
	if newBranch != "" {
		req["new_branch"] = newBranch
	}
	return f.postContents(ctx, kernel.Repo{Owner: owner, Name: repo}, req)
}

// CreateFiles commits files, keyed by path, as one commit on branch with
// token, every file created: into an empty repository too, whose branch
// it starts. It returns the commit's sha.
func (f *Forgejo) CreateFiles(ctx context.Context, token string, repo kernel.Repo, branch string, a Attribution, subject string, files map[string][]byte) (string, error) {
	ops := make([]map[string]string, 0, len(files))
	for _, path := range slices.Sorted(maps.Keys(files)) {
		ops = append(ops, map[string]string{"operation": "create", "path": path, "content": base64.StdEncoding.EncodeToString(files[path])})
	}
	return f.As("", token).postContents(ctx, repo, map[string]any{"branch": branch, "message": a.Message(subject), "files": ops})
}

// postContents is repoChangeFiles: one commit of req's files. Its answer
// holds each file's content again, so it is read up to the request's size
// past the usual bound.
func (f *Forgejo) postContents(ctx context.Context, r kernel.Repo, req map[string]any) (string, error) {
	owner, repo := r.Owner, r.Name
	payload := MustJSON(req)
	body, err := f.doLimit(ctx, http.MethodPost, fmt.Sprintf("/api/v1/repos/%s/%s/contents", owner, repo), payload, http.StatusCreated, f.callAuth(),
		MaxForgejoAnswer+len(payload), forgejoTimeout)
	if err != nil {
		return "", err
	}
	var res struct {
		Commit struct {
			SHA string `json:"sha"`
		} `json:"commit"`
	}
	if err := json.Unmarshal(body, &res); err != nil || res.Commit.SHA == "" {
		return "", fmt.Errorf("forgejo contents commit on %s/%s: no commit in the answer", owner, repo)
	}
	return res.Commit.SHA, nil
}

// ComparedCommit is one commit of a range: its sha, its message's first
// line, how many parents it has (a merge has two), and the commits that its
// message says it reverts (RevertedBy).
type ComparedCommit struct {
	SHA     string
	Subject string
	Parents int
	Reverts []string
}

// revertedCommit is the line git revert writes into a commit's message.
var revertedCommit = regexp.MustCompile(`(?m)^This reverts commit ([0-9a-f]{40})`)

// RevertedBy are the commits that message says its commit reverts.
func RevertedBy(message string) []string {
	var out []string
	for _, m := range revertedCommit.FindAllStringSubmatch(message, -1) {
		out = append(out, m[1])
	}
	return out
}

// RevertLines is subject with the lines of git revert for each of reverted, for
// a commit that carries the reverts of others.
func RevertLines(subject string, reverted []string) string {
	for i, sha := range reverted {
		if i == 0 {
			subject += "\n"
		}
		subject += "\nThis reverts commit " + sha + "."
	}
	return subject
}

// NetReverts are the commits outside a range that it leaves reverted, sorted:
// reverts holds what each commit of the range reverts, and a revert that a
// standing one of the range reverted again counts for nothing.
func NetReverts(reverts map[string][]string) []string {
	by := map[string][]string{}
	for sha, off := range reverts {
		for _, x := range off {
			by[x] = append(by[x], sha)
		}
	}
	undone := map[string]bool{}
	var isUndone func(sha string) bool
	isUndone = func(sha string) bool {
		if v, ok := undone[sha]; ok {
			return v
		}
		undone[sha] = false
		undone[sha] = slices.ContainsFunc(by[sha], func(c string) bool { return !isUndone(c) })
		return undone[sha]
	}
	return slices.DeleteFunc(slices.Sorted(maps.Keys(by)), func(sha string) bool {
		_, inside := reverts[sha]
		return inside || !isUndone(sha)
	})
}

// maxRangeCommits bounds the commits CommitsBetween reads: a range longer
// than this is an error naming it, not a read that grows with the work
// merged since.
const maxRangeCommits = 5000

// rangePageSize is the page size GetPagesUpTo asks for.
const rangePageSize = 50

// commitsQuery is the query of a commits listing without file lists, the
// answer's size set by its page alone.
func commitsQuery(head, base string, extra url.Values) string {
	q := url.Values{"sha": {head}, "stat": {"false"}, "verification": {"false"}, "files": {"false"}}
	if base != "" {
		q.Set("not", base)
	}
	for k, v := range extra {
		q[k] = v
	}
	return q.Encode()
}

// CommitsBetween lists what head has that base lacks, newest first, page
// by page without file lists: more than maxRangeCommits is an error.
func (f *Forgejo) CommitsBetween(ctx context.Context, owner, repo, base, head string) ([]ComparedCommit, error) {
	type listed struct {
		SHA    string `json:"sha"`
		Commit struct {
			Message string `json:"message"`
		} `json:"commit"`
		Parents []struct{} `json:"parents"`
	}
	path := fmt.Sprintf("/api/v1/repos/%s/%s/commits?%s&", owner, repo, commitsQuery(head, base, nil))
	all, _, err := GetPagesUpTo[listed](ctx, f.Call, path, maxRangeCommits/rangePageSize+1)
	if err != nil {
		return nil, err
	}
	if len(all) > maxRangeCommits {
		return nil, fmt.Errorf("more than %d commits between %s and %s in %s/%s: roll or merge in smaller steps, or move the base closer to the head", maxRangeCommits, base, head, owner, repo)
	}
	out := make([]ComparedCommit, len(all))
	for i, c := range all {
		out[i] = ComparedCommit{SHA: c.SHA, Subject: textutil.FirstLine(c.Commit.Message), Parents: len(c.Parents), Reverts: RevertedBy(c.Commit.Message)}
	}
	return out, nil
}

// errNoCommitsForPath is Forgejo 17.0.1's answer to a commits list with
// path whose range holds no commit that touched the path: a 404 with the
// message FileCommitsCount, where an empty list would be expected
// (internal/forgetest answers it so).
var errNoCommitsForPath = errors.New("no commit in the range touched the path")

// ChangedBetween reports whether a commit between base and head touched
// path: one commit asked for, never a file list.
func (f *Forgejo) ChangedBetween(ctx context.Context, owner, repo, base, head, path string) (bool, error) {
	body, err := f.Call(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%s/%s/commits?%s", owner, repo,
		commitsQuery(head, base, url.Values{"path": {path}, "limit": {"1"}})), nil, http.StatusOK)
	if errors.Is(err, errNoCommitsForPath) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var commits []struct{}
	if err := json.Unmarshal(body, &commits); err != nil {
		return false, fmt.Errorf("forgejo commits of %s between %s and %s: %w", path, base, head, err)
	}
	return len(commits) > 0, nil
}

// CommitChangedFiles are the files one commit changes, against its first parent.
func (f *Forgejo) CommitChangedFiles(ctx context.Context, owner, repo, sha string) ([]string, error) {
	body, err := f.Call(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%s/%s/git/commits/%s?stat=false&verification=false&files=true", owner, repo, url.PathEscape(sha)), nil, http.StatusOK)
	if err != nil {
		return nil, err
	}
	var res struct {
		Files []struct {
			Filename string `json:"filename"`
		} `json:"files"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, fmt.Errorf("forgejo commit %s: %w", sha, err)
	}
	out := make([]string, len(res.Files))
	for i, f := range res.Files {
		out[i] = f.Filename
	}
	return out, nil
}

// maxUntestedCommits bounds the commits TestedCommit walks past.
const maxUntestedCommits = 50

// TestedCommit is the commit whose main CI run stands for sha on main:
// the newest commit of sha's first-parent history that changes a file
// outside k8s/ or carries a commit status of a CI. The factory's main CI
// does not run for a push that changes only files under k8s/ (an empty push
// included), so such a commit carries none and the commit below it holds the
// same tested code; a project whose CI runs for it has its own. A status that
// factoryd posts itself (factory/...) tells of no run.
func (f *Forgejo) TestedCommit(ctx context.Context, repo kernel.Repo, sha string) (string, error) {
	at := sha
	for range maxUntestedCommits {
		body, err := f.Call(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%s/%s/git/commits/%s?stat=false&verification=false&files=true", repo.Owner, repo.Name, url.PathEscape(at)), nil, http.StatusOK)
		if err != nil {
			return "", err
		}
		type file struct {
			Filename string `json:"filename"`
		}
		var c struct {
			Files   []file `json:"files"`
			Parents []struct {
				SHA string `json:"sha"`
			} `json:"parents"`
		}
		if err := json.Unmarshal(body, &c); err != nil {
			return "", fmt.Errorf("forgejo commit %s: %w", at, err)
		}
		if len(c.Parents) == 0 || slices.ContainsFunc(c.Files, func(f file) bool { return !strings.HasPrefix(f.Filename, "k8s/") }) {
			return at, nil
		}
		cs, err := f.CombinedStatus(ctx, repo.Owner, repo.Name, at)
		if err != nil {
			return "", err
		}
		if slices.ContainsFunc(cs.Statuses, func(s CommitStatus) bool { return !strings.HasPrefix(s.Context, "factory/") }) {
			return at, nil
		}
		at = c.Parents[0].SHA
	}
	return "", fmt.Errorf("more than %d commits below %s in %s change only k8s/ and carry no status of a CI: no main CI run stands for it", maxUntestedCommits, textutil.ShortSHA(sha), repo)
}

// CommitParents are a commit's parents, the first parent first.
func (f *Forgejo) CommitParents(ctx context.Context, owner, repo, sha string) ([]string, error) {
	body, err := f.Call(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%s/%s/git/commits/%s?stat=false&verification=false&files=false", owner, repo, url.PathEscape(sha)), nil, http.StatusOK)
	if err != nil {
		return nil, err
	}
	var res struct {
		Parents []struct {
			SHA string `json:"sha"`
		} `json:"parents"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, fmt.Errorf("forgejo commit %s: %w", sha, err)
	}
	var out []string
	for _, p := range res.Parents {
		out = append(out, p.SHA)
	}
	return out, nil
}

// CommitTime is when sha was committed: for a merge made on the forge, the
// moment of the push.
func (f *Forgejo) CommitTime(ctx context.Context, owner, repo, sha string) (time.Time, error) {
	body, err := f.Call(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%s/%s/git/commits/%s?stat=false&verification=false&files=false", owner, repo, url.PathEscape(sha)), nil, http.StatusOK)
	if err != nil {
		return time.Time{}, err
	}
	var res struct {
		Created time.Time `json:"created"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return time.Time{}, fmt.Errorf("forgejo commit %s: %w", sha, err)
	}
	return res.Created, nil
}

// CommitCommitter is a commit's committer email and first parent ("" for a
// root commit): one commit object, no files.
func (f *Forgejo) CommitCommitter(ctx context.Context, owner, repo, sha string) (email, parent string, err error) {
	body, err := f.Call(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%s/%s/git/commits/%s?stat=false&verification=false&files=false", owner, repo, url.PathEscape(sha)), nil, http.StatusOK)
	if err != nil {
		return "", "", err
	}
	var res struct {
		Commit struct {
			Committer struct {
				Email string `json:"email"`
			} `json:"committer"`
		} `json:"commit"`
		Parents []struct {
			SHA string `json:"sha"`
		} `json:"parents"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return "", "", fmt.Errorf("forgejo commit %s/%s %s: %w", owner, repo, sha, err)
	}
	if len(res.Parents) > 0 {
		parent = res.Parents[0].SHA
	}
	return res.Commit.Committer.Email, parent, nil
}

// MergedPullRequest is a merged pull request as the roll's body and the
// revert pass read it.
type MergedPullRequest struct {
	Number      int64
	Title       string
	MergeCommit string
	HeadSHA     string
	Base        string
	MergedAt    time.Time
}

// wireClosedPR is a closed pull request of Forgejo's list.
type wireClosedPR struct {
	Number      int64      `json:"number"`
	Title       string     `json:"title"`
	Merged      bool       `json:"merged"`
	MergedAt    *time.Time `json:"merged_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	MergeCommit string     `json:"merge_commit_sha"`
	Base        struct {
		Ref string `json:"ref"`
	} `json:"base"`
	Head struct {
		SHA string `json:"sha"`
	} `json:"head"`
}

// closedPullRequests is page of repository's closed pull requests, the
// last updated first.
func (f *Forgejo) closedPullRequests(ctx context.Context, owner, repo string, page int) ([]wireClosedPR, error) {
	body, err := f.Call(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%s/%s/pulls?state=closed&sort=recentupdate&limit=50&page=%d", owner, repo, page), nil, http.StatusOK)
	if err != nil {
		return nil, err
	}
	var prs []wireClosedPR
	if err := json.Unmarshal(body, &prs); err != nil {
		return nil, fmt.Errorf("forgejo pulls of %s/%s: %w", owner, repo, err)
	}
	return prs, nil
}

func (p wireClosedPR) merged() MergedPullRequest {
	m := MergedPullRequest{Number: p.Number, Title: p.Title, MergeCommit: p.MergeCommit, HeadSHA: p.Head.SHA, Base: p.Base.Ref}
	if p.MergedAt != nil {
		m.MergedAt = *p.MergedAt
	}
	return m
}

// RecentMergedPullRequests lists the merged ones of the closed pull
// requests updated last.
func (f *Forgejo) RecentMergedPullRequests(ctx context.Context, owner, repo string) ([]MergedPullRequest, error) {
	prs, err := f.closedPullRequests(ctx, owner, repo, 1)
	if err != nil {
		return nil, err
	}
	var out []MergedPullRequest
	for _, p := range prs {
		if p.Merged {
			out = append(out, p.merged())
		}
	}
	return out, nil
}

// MergedPullRequestsSince lists the pull requests merged since since,
// reading the closed ones page by page until one was last updated before
// it.
func (f *Forgejo) MergedPullRequestsSince(ctx context.Context, owner, repo string, since time.Time) ([]MergedPullRequest, error) {
	var out []MergedPullRequest
	for page := 1; ; page++ {
		prs, err := f.closedPullRequests(ctx, owner, repo, page)
		if err != nil || len(prs) == 0 {
			return out, err
		}
		for _, p := range prs {
			if p.UpdatedAt.Before(since) {
				return out, nil
			}
			if p.Merged && p.MergedAt != nil && !p.MergedAt.Before(since) {
				out = append(out, p.merged())
			}
		}
	}
}

// FileChanges are the changes that bring ref of repo to files and delete
// the paths of gone it has.
func (f *Forgejo) FileChanges(ctx context.Context, repo kernel.Repo, ref string, files map[string][]byte, gone []string) ([]FileChange, error) {
	var out []FileChange
	for _, path := range slices.Concat(slices.Sorted(maps.Keys(files)), gone) {
		have, blob, err := f.FileContent(ctx, repo.Owner, repo.Name, ref, path)
		if err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return nil, err
		}
		content, keep := files[path]
		switch {
		case !keep && blob != "":
			out = append(out, FileChange{Path: path, Blob: blob, Delete: true})
		case keep && (blob == "" || !bytes.Equal(have, content)):
			out = append(out, FileChange{Path: path, Content: content, Blob: blob})
		}
	}
	return out, nil
}
