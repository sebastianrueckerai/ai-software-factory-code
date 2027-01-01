package forge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

// PackageVersion is one version of a package as Forgejo lists it.
type PackageVersion struct {
	Type      string    `json:"type"`
	Name      string    `json:"name"`
	Version   string    `json:"version"`
	CreatedAt time.Time `json:"created_at"`
}

// AdminPackages lists, as the site admin, every version of owner's
// packages whose name holds q ("" any).
func (f *Forgejo) AdminPackages(ctx context.Context, a AdminAuth, owner, q string) ([]PackageVersion, error) {
	return GetPages[PackageVersion](ctx, f.AdminCall(a), "/api/v1/packages/"+url.PathEscape(owner)+"?q="+url.QueryEscape(q)+"&")
}

// AdminDeletePackage deletes version p of owner's packages as the site
// admin; one already gone is no error.
func (f *Forgejo) AdminDeletePackage(ctx context.Context, a AdminAuth, owner string, p PackageVersion) error {
	path := fmt.Sprintf("/api/v1/packages/%s/%s/%s/%s", url.PathEscape(owner), url.PathEscape(p.Type), url.PathEscape(p.Name), url.PathEscape(p.Version))
	if _, err := f.AdminCall(a)(ctx, http.MethodDelete, path, nil, http.StatusNoContent); err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return err
	}
	return nil
}

// AdminDeletePackages deletes every version AdminPackages lists that drop
// picks (nil: every one) and says how many; an owner already gone holds
// none.
func (f *Forgejo) AdminDeletePackages(ctx context.Context, a AdminAuth, owner, q string, drop func(PackageVersion) bool) (int, error) {
	pkgs, err := f.AdminPackages(ctx, a, owner, q)
	if errors.Is(err, kernel.ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n := 0
	for _, p := range pkgs {
		if drop != nil && !drop(p) {
			continue
		}
		if err := f.AdminDeletePackage(ctx, a, owner, p); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// adminDeletePath deletes the object at path with the site admin's
// login, within timeout; one already gone is Gone.
func (f *Forgejo) adminDeletePath(ctx context.Context, a AdminAuth, path string, timeout time.Duration) (kube.Change, error) {
	_, err := f.doLimit(ctx, http.MethodDelete, path, nil, http.StatusNoContent, func(r *http.Request) { r.SetBasicAuth(a.User, a.Password) }, MaxForgejoAnswer, timeout)
	if errors.Is(err, kernel.ErrNotFound) {
		return kube.Gone, nil
	}
	if err != nil {
		return "", err
	}
	return kube.Deleted, nil
}

// AdminDeleteRepo deletes repo as the site admin; one already gone is
// Gone (a removal's second run, or a hand's).
func (f *Forgejo) AdminDeleteRepo(ctx context.Context, a AdminAuth, repo kernel.Repo) (kube.Change, error) {
	return f.adminDeletePath(ctx, a, "/api/v1/repos/"+repo.String(), repoDeleteTimeout)
}

// repoDeleteTimeout bounds a repository's delete. Forgejo answers once the
// repository's runs, packages and files are gone: 14 to 30 seconds for a
// project of 30 to 60 cards.
const repoDeleteTimeout = 2 * time.Minute

// AdminDeleteOrg deletes organisation org as the site admin; one already
// gone is Gone.
func (f *Forgejo) AdminDeleteOrg(ctx context.Context, a AdminAuth, org string) (kube.Change, error) {
	return f.adminDeletePath(ctx, a, "/api/v1/orgs/"+url.PathEscape(org), forgejoTimeout)
}

// AdminDeleteUser deletes user as the site admin (its tokens go with
// it); one already gone is Gone.
func (f *Forgejo) AdminDeleteUser(ctx context.Context, a AdminAuth, user string) (kube.Change, error) {
	return f.adminDeletePath(ctx, a, "/api/v1/admin/users/"+url.PathEscape(user), forgejoTimeout)
}

// RunAccount is a Forgejo user that factoryd makes for one run that writes the
// store. Its full name is the run's namespace.
type RunAccount struct {
	ID        int64  `json:"id"`
	Name      string `json:"login"`
	Namespace string `json:"full_name"`
	Email     string `json:"email"`
	Admin     *bool  `json:"is_admin"`
}

var runAccountName = regexp.MustCompile(`^run-[0-9]+-[0-9a-f]{8}$`)

// ErrNotRunAccount is a user with a run account's name that
// AdminPurgeRunAccount does not delete.
var ErrNotRunAccount = errors.New("factoryd does not delete this account")

// AdminCreateRunAccount creates the user name for the run of namespace, in no
// organisation.
func (f *Forgejo) AdminCreateRunAccount(ctx context.Context, a AdminAuth, name, namespace string) (RunAccount, error) {
	var u RunAccount
	body, err := f.adminCreateUser(ctx, a, name, namespace)
	if err == nil {
		err = json.Unmarshal(body, &u)
	}
	return u, err
}

// AdminRunAccounts lists every user with a run account's name.
func (f *Forgejo) AdminRunAccounts(ctx context.Context, a AdminAuth) ([]RunAccount, error) {
	all, err := GetPages[RunAccount](ctx, f.AdminCall(a), "/api/v1/admin/users?")
	return slices.DeleteFunc(all, func(u RunAccount) bool { return !runAccountName.MatchString(u.Name) }), err
}

// AdminPurgeRunAccount deletes u with its tokens and all that it owns; one
// gone by the time of the delete is no error. Forgejo's purge also deletes an organisation whose
// last owner u is, so a user that no run can have left is ErrNotRunAccount, and a
// check that Forgejo does not answer as expected fails. The organisations are
// read here. The email and the admin flag are as old as the list u comes from
// (AdminRunAccounts): only a site admin can change them.
func (f *Forgejo) AdminPurgeRunAccount(ctx context.Context, a AdminAuth, u RunAccount) error {
	switch {
	case !runAccountName.MatchString(u.Name):
		return fmt.Errorf("%w: its name is not one that factoryd gives", ErrNotRunAccount)
	case u.Email != ciUserEmail(u.Name):
		return fmt.Errorf("%w: its email is %q, and factoryd gives %q", ErrNotRunAccount, u.Email, ciUserEmail(u.Name))
	case u.Admin == nil:
		return fmt.Errorf("the account %s: Forgejo's answer does not say is_admin", u.Name)
	case *u.Admin:
		return fmt.Errorf("%w: it is a site admin", ErrNotRunAccount)
	}
	body, err := f.AdminCall(a)(ctx, http.MethodGet, "/api/v1/users/"+url.PathEscape(u.Name)+"/orgs", nil, http.StatusOK)
	if err != nil {
		return err
	}
	var orgs []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(body, &orgs); err != nil || orgs == nil {
		return fmt.Errorf("the organisations of %s: Forgejo's answer is no list (%v)", u.Name, err)
	}
	if len(orgs) > 1 {
		return fmt.Errorf("%w: it is in more than one organisation", ErrNotRunAccount)
	}
	for _, o := range orgs {
		owner, err := f.adminOwns(ctx, a, u.Name, o.Name)
		if err != nil {
			return err
		}
		if owner {
			return fmt.Errorf("%w: it owns the organisation %s", ErrNotRunAccount, o.Name)
		}
	}
	_, err = f.adminDeletePath(ctx, a, "/api/v1/admin/users/"+url.PathEscape(u.Name)+"?purge=true", forgejoTimeout)
	return err
}

// AdminDeleteTokens revokes user's tokens named name, as the site admin
// acting as user, and says how many; register minted git-<name> on
// factory-projects and project-<name> on factory-merge.
func (f *Forgejo) AdminDeleteTokens(ctx context.Context, a AdminAuth, user, name string) (int, error) {
	call := f.AdminCall(a)
	tokens, err := GetPages[TokenRef](ctx, call, "/api/v1/users/"+url.PathEscape(user)+"/tokens?sudo="+url.QueryEscape(user)+"&")
	if err != nil {
		return 0, err
	}
	n := 0
	for _, t := range tokens {
		if t.Name != name {
			continue
		}
		if _, err := call(ctx, http.MethodDelete, fmt.Sprintf("/api/v1/users/%s/tokens/%d?sudo=%s",
			url.PathEscape(user), t.ID, url.QueryEscape(user)), nil, http.StatusNoContent); err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return n, err
		}
		n++
	}
	return n, nil
}

// AdminPackageFiles lists, as the site admin, the names of the files of
// version p of owner's packages.
func (f *Forgejo) AdminPackageFiles(ctx context.Context, a AdminAuth, owner string, p PackageVersion) ([]string, error) {
	body, err := f.AdminCall(a)(ctx, http.MethodGet, fmt.Sprintf("/api/v1/packages/%s/%s/%s/%s/files", url.PathEscape(owner), url.PathEscape(p.Type),
		url.PathEscape(p.Name), url.PathEscape(p.Version)), nil, http.StatusOK)
	if err != nil {
		return nil, err
	}
	var files []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(body, &files); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(files))
	for _, f := range files {
		names = append(names, f.Name)
	}
	return names, nil
}

// SecretReader reads a kv-v2 secret's fields (openbao.Client).
type SecretReader interface {
	KV(ctx context.Context, path string) (map[string]string, error)
}

// AdminSecret is the kv-v2 secret with the Forgejo site admin's username
// and password, seeded by infra's seed-secrets.sh.
const AdminSecret = "factory/forgejo-admin" // #nosec G101 -- a secret's path, not a credential value

// AdminLogin reads the site admin's login from OpenBao; the caller holds it
// for one run and never logs it.
func AdminLogin(ctx context.Context, openBao SecretReader) (AdminAuth, error) {
	if openBao == nil {
		return AdminAuth{}, errors.New("the Forgejo admin's login: no OpenBao client")
	}
	kv, err := openBao.KV(ctx, AdminSecret)
	if err != nil {
		return AdminAuth{}, fmt.Errorf("the Forgejo admin's login: %w", err)
	}
	a := AdminAuth{User: kv["username"], Password: kv["password"]}
	if a.User == "" || a.Password == "" {
		return AdminAuth{}, fmt.Errorf("the Forgejo admin's login: %s lacks username or password", AdminSecret)
	}
	return a, nil
}
