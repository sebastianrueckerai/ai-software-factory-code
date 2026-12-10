package forgetest_test

import (
	"net/http"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
)

func adminCall(t *testing.T, f *forgetest.Forgejo, method, path string) int {
	t.Helper()
	req, _ := http.NewRequest(method, f.URL+path, nil)
	req.SetBasicAuth(f.AdminUser, f.AdminPassword)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	return res.StatusCode
}

// A site admin deletes package versions, and an organization or a user once
// no repository of it is left, as Forgejo does; the bot may do none of it.
func TestASiteAdminDeletesPackagesOrganizationsAndUsers(t *testing.T) {
	f := forgetest.New(t)
	f.AddOrg("acme", f.BotUser)
	f.AddUser("ci-acme", "pw")
	f.AddNamedToken("git-ci", "tok", "ci-acme")
	f.AddRepo("acme/app", nil)
	f.AddRepo("ci-acme/fork", nil)
	f.AddPackage("acme", "container", "app", "1")
	f.AddPackage("acme", "container", "app", "2")
	f.AddPackage("acme", "container", "lib", "1")

	if code := adminCall(t, f, http.MethodGet, "/api/v1/packages/acme?q=app"); code != 200 {
		t.Fatalf("list: %d", code)
	}
	if code := adminCall(t, f, http.MethodGet, "/api/v1/packages/nobody"); code != 404 {
		t.Fatalf("list of an unknown owner: %d, want 404", code)
	}
	if code, _ := call(t, f, http.MethodDelete, "/api/v1/orgs/acme", nil); code != 403 {
		t.Fatalf("the bot deleted an organization: %d, want 403", code)
	}
	if code := adminCall(t, f, http.MethodDelete, "/api/v1/packages/acme/container/app/1"); code != 204 {
		t.Fatalf("delete a version: %d", code)
	}
	if code := adminCall(t, f, http.MethodDelete, "/api/v1/packages/acme/container/app/1"); code != 404 {
		t.Fatalf("delete it again: %d, want 404", code)
	}
	if got := f.Packages("acme"); len(got) != 2 || got[0].Version != "2" || got[1].Name != "lib" {
		t.Fatalf("packages %+v, want app 2 and lib 1", got)
	}
	if code := adminCall(t, f, http.MethodDelete, "/api/v1/orgs/acme"); code != 422 {
		t.Fatalf("an organization with a repository: %d, want 422", code)
	}
	if code := adminCall(t, f, http.MethodDelete, "/api/v1/admin/users/ci-acme"); code != 422 {
		t.Fatalf("a user with a repository: %d, want 422", code)
	}
	if code := adminCall(t, f, http.MethodDelete, "/api/v1/repos/acme/app"); code != 204 {
		t.Fatalf("delete the repository: %d", code)
	}
	if code := adminCall(t, f, http.MethodDelete, "/api/v1/repos/ci-acme/fork"); code != 204 {
		t.Fatalf("delete the other repository: %d", code)
	}
	if code := adminCall(t, f, http.MethodDelete, "/api/v1/orgs/acme"); code != 204 {
		t.Fatalf("delete the organization: %d", code)
	}
	if code := adminCall(t, f, http.MethodDelete, "/api/v1/orgs/acme"); code != 404 {
		t.Fatalf("delete it again: %d, want 404", code)
	}
	if f.Org("acme") != nil || len(f.Packages("acme")) != 0 {
		t.Fatal("the organization or its packages are left")
	}
	if code := adminCall(t, f, http.MethodDelete, "/api/v1/admin/users/ci-acme"); code != 204 {
		t.Fatalf("delete the user: %d", code)
	}
	if f.User("ci-acme") != nil || len(f.Tokens("ci-acme")) != 0 {
		t.Fatal("the user or its tokens are left")
	}
}

// A pattern that Fail set answers 500 until Unhandle gives it back to the fake.
func TestUnhandleGivesAFailedRouteBackToTheFake(t *testing.T) {
	f := forgetest.New(t)
	f.AddOrg("acme", f.BotUser)
	f.Fail("GET /api/v1/orgs/acme", http.StatusInternalServerError, `{"message":"boom"}`)
	f.Fail("GET /api/v1/orgs/other", http.StatusInternalServerError, `{"message":"boom"}`)
	if code, _ := call(t, f, http.MethodGet, "/api/v1/orgs/acme", nil); code != 500 {
		t.Fatalf("failed route: %d, want 500", code)
	}
	f.Unhandle("GET /api/v1/orgs/acme")
	if code, _ := call(t, f, http.MethodGet, "/api/v1/orgs/acme", nil); code != 200 {
		t.Fatalf("after Unhandle: %d, want 200", code)
	}
	if code, _ := call(t, f, http.MethodGet, "/api/v1/orgs/other", nil); code != 500 {
		t.Fatalf("another failed route: %d, want 500", code)
	}
}
