package forge

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

// Forgejo calls for a project's objects: the projects
// token (factory-projects, owner of every project organisation) for
// everything in a project repository; the site admin's basic auth, at
// registration only, for the organisation, the repository, the CI user
// and every token.

func (f *Forgejo) projectsCall(ctx context.Context, method, path string, payload []byte, wantStatus int) ([]byte, error) {
	return f.do(ctx, method, path, payload, wantStatus, func(r *http.Request) {
		r.Header.Set("Authorization", "token "+f.ProjectsToken)
	})
}

func (f *Forgejo) TokenCall(token string) func(context.Context, string, string, []byte, int) ([]byte, error) {
	return func(ctx context.Context, method, path string, payload []byte, wantStatus int) ([]byte, error) {
		return f.do(ctx, method, path, payload, wantStatus, func(r *http.Request) {
			r.Header.Set("Authorization", "token "+token)
		})
	}
}

// AdminAuth is the Forgejo site admin's login, read from OpenBao for one
// registration and never stored.
type AdminAuth struct{ User, Password string }

func (f *Forgejo) AdminCall(a AdminAuth) func(context.Context, string, string, []byte, int) ([]byte, error) {
	return func(ctx context.Context, method, path string, payload []byte, wantStatus int) ([]byte, error) {
		return f.do(ctx, method, path, payload, wantStatus, func(r *http.Request) { r.SetBasicAuth(a.User, a.Password) })
	}
}

func MustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // only maps and structs of plain fields reach here
	}
	return b
}

// ProjectRepoAccess reads whether the projects token sees repo and
// administers it; a repository it cannot see answers not found.
func (f *Forgejo) ProjectRepoAccess(ctx context.Context, repo kernel.Repo) (exists, admin bool, err error) {
	body, err := f.projectsCall(ctx, http.MethodGet, "/api/v1/repos/"+repo.String(), nil, http.StatusOK)
	if errors.Is(err, kernel.ErrNotFound) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	var res struct {
		Permissions struct {
			Admin bool `json:"admin"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return false, false, fmt.Errorf("forgejo repository %s: %w", repo, err)
	}
	return true, res.Permissions.Admin, nil
}

// Hook is a repository webhook as far as registration keeps it.
type Hook struct {
	ID     int64    `json:"id"`
	Type   string   `json:"type"`
	Active bool     `json:"active"`
	Events []string `json:"events"`
	Config struct {
		URL         string `json:"url"`
		ContentType string `json:"content_type"`
	} `json:"config"`
}

func (f *Forgejo) ProjectHooks(ctx context.Context, repo kernel.Repo) ([]Hook, error) {
	return f.Hooks(ctx, repo, f.ProjectsToken)
}

// Hooks lists repo's webhooks with token, whose user must administer it.
func (f *Forgejo) Hooks(ctx context.Context, repo kernel.Repo, token string) ([]Hook, error) {
	return GetPages[Hook](ctx, f.TokenCall(token), "/api/v1/repos/"+repo.String()+"/hooks?")
}

// SaveProjectHook creates the webhook, after deleting hook id (0: none).
// Forgejo's hook edit ignores the secret and the package, action run and
// workflow events, so a hook that differs is made again: a delivery
// between the delete and the create is lost.
func (f *Forgejo) SaveProjectHook(ctx context.Context, repo kernel.Repo, id int64, hookURL, secret string, events []string) error {
	if id != 0 {
		_, err := f.projectsCall(ctx, http.MethodDelete, fmt.Sprintf("/api/v1/repos/%s/hooks/%d", repo, id), nil, http.StatusNoContent)
		if err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return err
		}
	}
	opt := map[string]any{"type": "forgejo", "active": true, "branch_filter": "*", "events": events,
		"config": map[string]string{"url": hookURL, "content_type": "json", "secret": secret}}
	_, err := f.projectsCall(ctx, http.MethodPost, "/api/v1/repos/"+repo.String()+"/hooks", MustJSON(opt), http.StatusCreated)
	return err
}

// CollaboratorPermission is user's permission on repo as a collaborator,
// "" when it is none.
func (f *Forgejo) CollaboratorPermission(ctx context.Context, repo kernel.Repo, user string) (string, error) {
	return collaboratorPermission(ctx, f.projectsCall, repo, user)
}

func collaboratorPermission(ctx context.Context, call func(context.Context, string, string, []byte, int) ([]byte, error), repo kernel.Repo, user string) (string, error) {
	body, err := call(ctx, http.MethodGet, "/api/v1/repos/"+repo.String()+"/collaborators/"+url.PathEscape(user)+"/permission", nil, http.StatusOK)
	if errors.Is(err, kernel.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var res struct {
		Permission string `json:"permission"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return "", fmt.Errorf("forgejo permission of %s on %s: %w", user, repo, err)
	}
	return res.Permission, nil
}

func addCollaborator(ctx context.Context, call func(context.Context, string, string, []byte, int) ([]byte, error), repo kernel.Repo, user, permission string) error {
	_, err := call(ctx, http.MethodPut, "/api/v1/repos/"+repo.String()+"/collaborators/"+url.PathEscape(user),
		MustJSON(map[string]string{"permission": permission}), http.StatusNoContent)
	return err
}

// ProjectCollaborators are repo's direct collaborators' logins.
func (f *Forgejo) ProjectCollaborators(ctx context.Context, repo kernel.Repo) ([]string, error) {
	users, err := GetPages[struct {
		Login string `json:"login"`
	}](ctx, f.projectsCall, "/api/v1/repos/"+repo.String()+"/collaborators?")
	if err != nil {
		return nil, err
	}
	logins := make([]string, len(users))
	for i, u := range users {
		logins[i] = u.Login
	}
	return logins, nil
}

// RemoveProjectCollaborator takes user off repo's collaborators.
func (f *Forgejo) RemoveProjectCollaborator(ctx context.Context, repo kernel.Repo, user string) error {
	_, err := f.projectsCall(ctx, http.MethodDelete, "/api/v1/repos/"+repo.String()+"/collaborators/"+url.PathEscape(user), nil, http.StatusNoContent)
	return err
}

func (f *Forgejo) AddProjectCollaborator(ctx context.Context, repo kernel.Repo, user, permission string) error {
	return addCollaborator(ctx, f.projectsCall, repo, user, permission)
}

// BranchProtection is the part of a branch protection registration sets.
type BranchProtection struct {
	EnablePush                  bool     `json:"enable_push"`
	EnablePushWhitelist         bool     `json:"enable_push_whitelist"`
	PushWhitelistUsernames      []string `json:"push_whitelist_usernames"`
	EnableMergeWhitelist        bool     `json:"enable_merge_whitelist"`
	MergeWhitelistUsernames     []string `json:"merge_whitelist_usernames"`
	EnableApprovalsWhitelist    bool     `json:"enable_approvals_whitelist"`
	ApprovalsWhitelistUsernames []string `json:"approvals_whitelist_username"`
	RequiredApprovals           int      `json:"required_approvals"`
	ApplyToAdmins               bool     `json:"apply_to_admins"`
	BlockOnRejectedReviews      bool     `json:"block_on_rejected_reviews"`
	DismissStaleApprovals       bool     `json:"dismiss_stale_approvals"`
	EnableStatusCheck           bool     `json:"enable_status_check"`
	ProtectedFilePatterns       string   `json:"protected_file_patterns"`
	UnprotectedFilePatterns     string   `json:"unprotected_file_patterns"`
	PushWhitelistDeployKeys     bool     `json:"push_whitelist_deploy_keys"`
}

func (b BranchProtection) Equal(o BranchProtection) bool {
	norm := func(p BranchProtection) BranchProtection {
		for _, l := range []*[]string{&p.PushWhitelistUsernames, &p.MergeWhitelistUsernames, &p.ApprovalsWhitelistUsernames} {
			*l = slices.Sorted(slices.Values(kernel.NonNil(*l)))
		}
		return p
	}
	a, c := norm(b), norm(o)
	return slices.Equal(a.PushWhitelistUsernames, c.PushWhitelistUsernames) &&
		slices.Equal(a.MergeWhitelistUsernames, c.MergeWhitelistUsernames) &&
		slices.Equal(a.ApprovalsWhitelistUsernames, c.ApprovalsWhitelistUsernames) &&
		a.EnablePush == c.EnablePush && a.EnablePushWhitelist == c.EnablePushWhitelist &&
		a.EnableMergeWhitelist == c.EnableMergeWhitelist && a.EnableApprovalsWhitelist == c.EnableApprovalsWhitelist &&
		a.RequiredApprovals == c.RequiredApprovals && a.ApplyToAdmins == c.ApplyToAdmins &&
		a.BlockOnRejectedReviews == c.BlockOnRejectedReviews && a.DismissStaleApprovals == c.DismissStaleApprovals &&
		a.EnableStatusCheck == c.EnableStatusCheck && a.ProtectedFilePatterns == c.ProtectedFilePatterns &&
		a.UnprotectedFilePatterns == c.UnprotectedFilePatterns && a.PushWhitelistDeployKeys == c.PushWhitelistDeployKeys
}

// ProjectBranchProtection reads branch's protection; false when it has none.
func (f *Forgejo) ProjectBranchProtection(ctx context.Context, repo kernel.Repo, branch string) (BranchProtection, bool, error) {
	body, err := f.projectsCall(ctx, http.MethodGet, "/api/v1/repos/"+repo.String()+"/branch_protections/"+url.PathEscape(branch), nil, http.StatusOK)
	if errors.Is(err, kernel.ErrNotFound) {
		return BranchProtection{}, false, nil
	}
	if err != nil {
		return BranchProtection{}, false, err
	}
	var b BranchProtection
	if err := json.Unmarshal(body, &b); err != nil {
		return BranchProtection{}, false, fmt.Errorf("forgejo protection of %s %s: %w", repo, branch, err)
	}
	return b, true, nil
}

// NoMain is DeployBranch before main's first push.
const NoMain kube.Change = "waiting: main has no commit yet"

// ProjectBranchExists reports whether repo has branch.
func (f *Forgejo) ProjectBranchExists(ctx context.Context, repo kernel.Repo, branch string) (bool, error) {
	_, err := f.projectsCall(ctx, http.MethodGet, "/api/v1/repos/"+repo.String()+"/branches/"+url.PathEscape(branch), nil, http.StatusOK)
	if errors.Is(err, kernel.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// EnsureBranchFrom creates branch at from's head unless branch exists.
func (f *Forgejo) EnsureBranchFrom(ctx context.Context, repo kernel.Repo, branch, from string) (kube.Change, error) {
	if ok, err := f.ProjectBranchExists(ctx, repo, branch); ok || err != nil {
		return kube.Unchanged, err
	}
	ok, err := f.ProjectBranchExists(ctx, repo, from)
	if err != nil {
		return "", err
	}
	if !ok {
		return NoMain, nil
	}
	_, err = f.projectsCall(ctx, http.MethodPost, "/api/v1/repos/"+repo.String()+"/branches",
		MustJSON(map[string]string{"new_branch_name": branch, "old_branch_name": from}), http.StatusCreated)
	return kube.Created, err
}

// SaveProjectBranchProtection creates branch's protection or edits it to b.
func (f *Forgejo) SaveProjectBranchProtection(ctx context.Context, repo kernel.Repo, branch string, b BranchProtection, exists bool) error {
	// an absent list leaves Forgejo's as it is on edit
	b.PushWhitelistUsernames, b.MergeWhitelistUsernames = kernel.NonNil(b.PushWhitelistUsernames), kernel.NonNil(b.MergeWhitelistUsernames)
	b.ApprovalsWhitelistUsernames = kernel.NonNil(b.ApprovalsWhitelistUsernames)
	if !exists {
		opt := map[string]any{}
		json.Unmarshal(MustJSON(b), &opt) // #nosec G104 -- round trip of a struct just marshalled
		opt["rule_name"] = branch
		_, err := f.projectsCall(ctx, http.MethodPost, "/api/v1/repos/"+repo.String()+"/branch_protections", MustJSON(opt), http.StatusCreated)
		return err
	}
	_, err := f.projectsCall(ctx, http.MethodPatch, "/api/v1/repos/"+repo.String()+"/branch_protections/"+url.PathEscape(branch), MustJSON(b), http.StatusOK)
	return err
}

// DeleteProjectBranchProtection takes branch's protection away; none is no error.
func (f *Forgejo) DeleteProjectBranchProtection(ctx context.Context, repo kernel.Repo, branch string) error {
	_, err := f.projectsCall(ctx, http.MethodDelete, "/api/v1/repos/"+repo.String()+"/branch_protections/"+url.PathEscape(branch), nil, http.StatusNoContent)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil
	}
	return err
}

// ActionSecretNames lists repo's Actions secrets by name.
func (f *Forgejo) ActionSecretNames(ctx context.Context, repo kernel.Repo) ([]string, error) {
	secrets, err := GetPages[struct {
		Name string `json:"name"`
	}](ctx, f.projectsCall, "/api/v1/repos/"+repo.String()+"/actions/secrets?")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, s := range secrets {
		names = append(names, s.Name)
	}
	return names, nil
}

// PutActionSecret creates or replaces repo's Actions secret name.
func (f *Forgejo) PutActionSecret(ctx context.Context, repo kernel.Repo, name, value string) error {
	_, err := f.projectsCall(ctx, http.MethodPut, "/api/v1/repos/"+repo.String()+"/actions/secrets/"+url.PathEscape(name),
		MustJSON(map[string]string{"data": value}), anySuccess)
	return err
}

// DeleteActionSecret deletes repo's Actions secret name; one already gone is
// no error.
func (f *Forgejo) DeleteActionSecret(ctx context.Context, repo kernel.Repo, name string) error {
	_, err := f.projectsCall(ctx, http.MethodDelete, "/api/v1/repos/"+repo.String()+"/actions/secrets/"+url.PathEscape(name), nil, http.StatusNoContent)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil
	}
	return err
}

// IsCollaborator reports whether user is a direct collaborator on repo.
func (f *Forgejo) IsCollaborator(ctx context.Context, repo kernel.Repo, user string) (bool, error) {
	_, err := f.projectsCall(ctx, http.MethodGet, "/api/v1/repos/"+repo.String()+"/collaborators/"+url.PathEscape(user), nil, http.StatusNoContent)
	if errors.Is(err, kernel.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// AdminAddCollaborator makes user a collaborator on repo with the site
// admin's login.
func (f *Forgejo) AdminAddCollaborator(ctx context.Context, a AdminAuth, repo kernel.Repo, user, permission string) error {
	return addCollaborator(ctx, f.AdminCall(a), repo, user, permission)
}

// DeployKey is a repository deploy key: Key is its public half as Forgejo
// holds it.
type DeployKey struct {
	ID       int64  `json:"id"`
	Key      string `json:"key"`
	Title    string `json:"title"`
	ReadOnly bool   `json:"read_only"`
}

func (f *Forgejo) DeployKeys(ctx context.Context, repo kernel.Repo) ([]DeployKey, error) {
	return GetPages[DeployKey](ctx, f.projectsCall, "/api/v1/repos/"+repo.String()+"/keys?")
}

func (f *Forgejo) DeleteDeployKey(ctx context.Context, repo kernel.Repo, id int64) error {
	_, err := f.projectsCall(ctx, http.MethodDelete, fmt.Sprintf("/api/v1/repos/%s/keys/%d", repo, id), nil, http.StatusNoContent)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil
	}
	return err
}

// AddDeployKey adds a deploy key, with write unless readOnly.
func (f *Forgejo) AddDeployKey(ctx context.Context, repo kernel.Repo, title, publicKey string, readOnly bool) (int64, error) {
	body, err := f.projectsCall(ctx, http.MethodPost, "/api/v1/repos/"+repo.String()+"/keys",
		MustJSON(map[string]any{"title": title, "key": publicKey, "read_only": readOnly}), http.StatusCreated)
	if err != nil {
		return 0, err
	}
	var key DeployKey
	if err := json.Unmarshal(body, &key); err != nil {
		return 0, err
	}
	return key.ID, nil
}

func AdminExists(ctx context.Context, call func(context.Context, string, string, []byte, int) ([]byte, error), path string) (bool, []byte, error) {
	body, err := call(ctx, http.MethodGet, path, nil, http.StatusOK)
	if errors.Is(err, kernel.ErrNotFound) {
		return false, nil, nil
	}
	return err == nil, body, err
}

// AdminEnsureOrg creates organisation org owned by owner, private; an
// existing one must have owner among its owners.
func (f *Forgejo) AdminEnsureOrg(ctx context.Context, a AdminAuth, org, owner string) (kube.Change, error) {
	call := f.AdminCall(a)
	exists, _, err := AdminExists(ctx, call, "/api/v1/orgs/"+url.PathEscape(org))
	if err != nil {
		return "", err
	}
	if !exists {
		_, err := call(ctx, http.MethodPost, "/api/v1/admin/users/"+url.PathEscape(owner)+"/orgs",
			MustJSON(map[string]string{"username": org, "visibility": "private"}), http.StatusCreated)
		return kube.Created, err
	}
	body, err := call(ctx, http.MethodGet, "/api/v1/users/"+url.PathEscape(owner)+"/orgs/"+url.PathEscape(org)+"/permissions", nil, http.StatusOK)
	if err != nil {
		return "", err
	}
	var perm struct {
		Owner bool `json:"is_owner"`
	}
	if err := json.Unmarshal(body, &perm); err != nil {
		return "", err
	}
	if !perm.Owner {
		return "", fmt.Errorf("organisation %s exists and %s does not own it", org, owner)
	}
	return kube.Unchanged, nil
}

// AdminEnsureRepo creates repo in its organisation, private and empty:
// main's first commit is the project's own, so DeployBranch starts from it.
func (f *Forgejo) AdminEnsureRepo(ctx context.Context, a AdminAuth, repo kernel.Repo) (kube.Change, error) {
	call := f.AdminCall(a)
	exists, _, err := AdminExists(ctx, call, "/api/v1/repos/"+repo.String())
	if err != nil || exists {
		return kube.Unchanged, err
	}
	_, err = call(ctx, http.MethodPost, "/api/v1/orgs/"+url.PathEscape(repo.Owner)+"/repos",
		MustJSON(map[string]any{"name": repo.Name, "private": true, "default_branch": "main"}), http.StatusCreated)
	return kube.Created, err
}

// MigrateTimeout bounds Forgejo's migrate, which answers once the clone is
// done and finishes it even when the caller stops waiting.
const MigrateTimeout = 10 * time.Minute

// AdminMigrateRepo makes repo, private, Forgejo's copy of the GitHub
// repository at cloneAddr, read with token ("" for a public one): no
// mirror, the copy is the project's own.
func (f *Forgejo) AdminMigrateRepo(ctx context.Context, a AdminAuth, repo kernel.Repo, cloneAddr, token string) error {
	client := http.Client{}
	if f.HTTP != nil {
		client = *f.HTTP
	}
	client.Timeout = MigrateTimeout
	g := *f
	g.HTTP = &client
	_, err := g.AdminCall(a)(ctx, http.MethodPost, "/api/v1/repos/migrate", MustJSON(map[string]any{"clone_addr": cloneAddr, "auth_token": token,
		"repo_owner": repo.Owner, "repo_name": repo.Name, "service": "github", "private": true, "mirror": false}), http.StatusCreated)
	return err
}

// MainAsDefault makes main repo's default branch, started at the default
// branch's head; false: repo is empty.
func (f *Forgejo) MainAsDefault(ctx context.Context, repo kernel.Repo) (bool, error) {
	body, err := f.projectsCall(ctx, http.MethodGet, "/api/v1/repos/"+repo.String(), nil, http.StatusOK)
	if err != nil {
		return false, err
	}
	var res struct {
		DefaultBranch string `json:"default_branch"`
		Empty         bool   `json:"empty"`
	}
	if err := json.Unmarshal(body, &res); err != nil || res.Empty {
		return false, err
	}
	if _, err := f.EnsureBranchFrom(ctx, repo, "main", res.DefaultBranch); err != nil {
		return false, err
	}
	_, err = f.projectsCall(ctx, http.MethodPatch, "/api/v1/repos/"+repo.String(), MustJSON(map[string]string{"default_branch": "main"}), http.StatusOK)
	return err == nil, err
}

// ProjectFileExists reports whether repo has path at ref.
func (f *Forgejo) ProjectFileExists(ctx context.Context, repo kernel.Repo, ref, path string) (bool, error) {
	_, err := f.projectsCall(ctx, http.MethodGet, "/api/v1/repos/"+repo.String()+"/contents/"+path+"?ref="+url.QueryEscape(ref), nil, http.StatusOK)
	if errors.Is(err, kernel.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// AdminEnsureUser creates user with a random password nobody keeps: its
// tokens are minted with sudo.
func (f *Forgejo) AdminEnsureUser(ctx context.Context, a AdminAuth, user string) (kube.Change, error) {
	call := f.AdminCall(a)
	exists, body, err := AdminExists(ctx, call, "/api/v1/users/"+url.PathEscape(user))
	if err != nil {
		return "", err
	}
	if exists {
		var u struct {
			Email string `json:"email"`
		}
		if err := json.Unmarshal(body, &u); err != nil {
			return "", err
		}
		if u.Email != ciUserEmail(user) {
			return "", fmt.Errorf("a user %s exists that registration did not make (email %q): refusing to adopt it", user, u.Email)
		}
		return kube.Unchanged, nil
	}
	pw := make([]byte, 24)
	if _, err := rand.Read(pw); err != nil {
		panic(err) // crypto/rand never fails on Linux
	}
	_, err = call(ctx, http.MethodPost, "/api/v1/admin/users", MustJSON(map[string]any{"username": user,
		"email": ciUserEmail(user), "password": hex.EncodeToString(pw), "must_change_password": false, "visibility": "private"}),
		http.StatusCreated)
	return kube.Created, err
}

// ciUserEmail is the address registration gives a CI user, which tells
// its own users from others of the same name.
func ciUserEmail(user string) string { return user + "@factory.local" }

// packageWriteOnly reports whether a team's units are package write and
// nothing else, on no repository.
func packageWriteOnly(allRepos bool, units map[string]string) bool {
	if allRepos || units["repo.packages"] != "write" {
		return false
	}
	for unit, mode := range units {
		if unit != "repo.packages" && mode != "none" {
			return false
		}
	}
	return true
}

// AdminEnsurePackageTeam keeps team in org with package write on no
// repository, and member in it.
func (f *Forgejo) AdminEnsurePackageTeam(ctx context.Context, a AdminAuth, org, team, member string) (kube.Change, error) {
	call := f.AdminCall(a)
	teams, err := GetPages[struct {
		ID       int64             `json:"id"`
		Name     string            `json:"name"`
		AllRepos bool              `json:"includes_all_repositories"`
		Units    map[string]string `json:"units_map"`
	}](ctx, call, "/api/v1/orgs/"+url.PathEscape(org)+"/teams?")
	if err != nil {
		return "", err
	}
	c, id := kube.Unchanged, int64(0)
	for _, t := range teams {
		if t.Name == team {
			if !packageWriteOnly(t.AllRepos, t.Units) {
				return "", fmt.Errorf("a team %s exists in %s with more than package write (%v, all repositories %v): refusing to adopt it", team, org, t.Units, t.AllRepos)
			}
			id = t.ID
		}
	}
	if id == 0 {
		body, err := call(ctx, http.MethodPost, "/api/v1/orgs/"+url.PathEscape(org)+"/teams", MustJSON(map[string]any{
			"name": team, "permission": "write", "includes_all_repositories": false, "can_create_org_repo": false,
			"units": []string{"repo.packages"}, "units_map": map[string]string{"repo.packages": "write"}}), http.StatusCreated)
		if err != nil {
			return "", err
		}
		var t struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal(body, &t); err != nil {
			return "", err
		}
		c, id = kube.Created, t.ID
	}
	inTeam, _, err := AdminExists(ctx, call, fmt.Sprintf("/api/v1/teams/%d/members/%s", id, url.PathEscape(member)))
	if err != nil || inTeam {
		return c, err
	}
	if _, err := call(ctx, http.MethodPut, fmt.Sprintf("/api/v1/teams/%d/members/%s", id, url.PathEscape(member)), nil, http.StatusNoContent); err != nil {
		return "", err
	}
	if c == kube.Unchanged {
		c = kube.Updated
	}
	return c, nil
}

// AdminTokenNames are the names of user's tokens, as the site admin acting as
// user.
func (f *Forgejo) AdminTokenNames(ctx context.Context, a AdminAuth, user string) ([]string, error) {
	tokens, err := GetPages[TokenRef](ctx, f.AdminCall(a), "/api/v1/users/"+url.PathEscape(user)+"/tokens?sudo="+url.QueryEscape(user)+"&")
	names := make([]string, 0, len(tokens))
	for _, t := range tokens {
		names = append(names, t.Name)
	}
	return names, err
}

// AdminMintToken revokes user's tokens named name and mints a fresh one
// with scopes, limited to repos when given, as the site admin acting as
// user.
func (f *Forgejo) AdminMintToken(ctx context.Context, a AdminAuth, user, name string, scopes []string, repos []kernel.Repo) (string, error) {
	call := f.AdminCall(a)
	tokens, err := GetPages[TokenRef](ctx, call, "/api/v1/users/"+url.PathEscape(user)+"/tokens?sudo="+url.QueryEscape(user)+"&")
	if err != nil {
		return "", err
	}
	for _, t := range tokens {
		if t.Name != name {
			continue
		}
		if _, err := call(ctx, http.MethodDelete, fmt.Sprintf("/api/v1/users/%s/tokens/%d?sudo=%s", url.PathEscape(user), t.ID, url.QueryEscape(user)),
			nil, http.StatusNoContent); err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return "", err
		}
	}
	opt := map[string]any{"name": name, "scopes": scopes}
	if len(repos) > 0 {
		opt["repositories"] = repos
	}
	body, err := call(ctx, http.MethodPost, "/api/v1/users/"+url.PathEscape(user)+"/tokens?sudo="+url.QueryEscape(user), MustJSON(opt), http.StatusCreated)
	if err != nil {
		return "", err
	}
	var res struct {
		SHA1 string `json:"sha1"`
	}
	if err := json.Unmarshal(body, &res); err != nil || res.SHA1 == "" {
		return "", fmt.Errorf("forgejo mint %s for %s: no token in the answer (%v)", name, user, err)
	}
	return res.SHA1, nil
}

// PushMirror is one of a repository's push mirrors: LastUpdate is zero
// before its first sync.
type PushMirror struct {
	RemoteName    string    `json:"remote_name"`
	RemoteAddress string    `json:"remote_address"`
	LastUpdate    time.Time `json:"last_update"`
	LastError     string    `json:"last_error"`
	// BranchFilter is the branches it pushes, "" for every branch.
	BranchFilter string `json:"branch_filter"`
}

// PushMirrors are repo's push mirrors, each address without a login.
func (f *Forgejo) PushMirrors(ctx context.Context, repo kernel.Repo) ([]PushMirror, error) {
	ms, err := GetPages[PushMirror](ctx, f.projectsCall, "/api/v1/repos/"+repo.String()+"/push_mirrors?")
	for i := range ms {
		u, err := url.Parse(ms[i].RemoteAddress)
		ms[i].RemoteAddress = ""
		if err == nil {
			u.User = nil
			ms[i].RemoteAddress = u.String()
		}
		if ms[i].LastUpdate.Unix() <= 0 {
			ms[i].LastUpdate = time.Time{}
		}
	}
	return ms, err
}

// AddPushMirror makes Forgejo push repo's main, no other branch, to address as
// username with token on every commit and every 8 h.
func (f *Forgejo) AddPushMirror(ctx context.Context, repo kernel.Repo, address, username, token string) error {
	_, err := f.projectsCall(ctx, http.MethodPost, "/api/v1/repos/"+repo.String()+"/push_mirrors", MustJSON(map[string]any{
		"remote_address": address, "remote_username": username, "remote_password": token, "interval": "8h", "sync_on_commit": true, "branch_filter": kernel.MainBranch}), anySuccess)
	return err
}

// SyncPushMirrors makes Forgejo push repo to each of its push mirrors now.
func (f *Forgejo) SyncPushMirrors(ctx context.Context, repo kernel.Repo) error {
	_, err := f.projectsCall(ctx, http.MethodPost, "/api/v1/repos/"+repo.String()+"/push_mirrors-sync", nil, anySuccess)
	return err
}

// ProjectRepoSize is repo's size in KiB as Forgejo counts it.
func (f *Forgejo) ProjectRepoSize(ctx context.Context, repo kernel.Repo) (int64, error) {
	b, err := f.projectsCall(ctx, http.MethodGet, "/api/v1/repos/"+repo.String(), nil, http.StatusOK)
	if err != nil {
		return 0, err
	}
	var r struct {
		Size int64 `json:"size"`
	}
	err = json.Unmarshal(b, &r)
	return r.Size, err
}

// DeletePushMirror deletes repo's push mirror name; one already gone is
// no error.
func (f *Forgejo) DeletePushMirror(ctx context.Context, repo kernel.Repo, name string) error {
	_, err := f.projectsCall(ctx, http.MethodDelete, "/api/v1/repos/"+repo.String()+"/push_mirrors/"+url.PathEscape(name), nil, anySuccess)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil
	}
	return err
}

// MajorVersion is the Forgejo server's major version, from the version
// endpoint, which needs no login.
func (f *Forgejo) MajorVersion(ctx context.Context) (int, error) {
	body, err := f.do(ctx, http.MethodGet, "/api/v1/version", nil, http.StatusOK, func(*http.Request) {})
	if err != nil {
		return 0, err
	}
	var res struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return 0, fmt.Errorf("forgejo version: %w", err)
	}
	major, _, _ := strings.Cut(strings.TrimPrefix(res.Version, "v"), ".")
	n, err := strconv.Atoi(major)
	if err != nil {
		return 0, fmt.Errorf("forgejo version %q: no major number", res.Version)
	}
	return n, nil
}
