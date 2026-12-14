package roll_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// rkAPI is the /release endpoint on the rig's store, served on the route a
// promote job asks, with the read token of sf-demo-app.
type rkAPI struct {
	*rkRig
	h     http.Handler
	token string
}

func newRkAPI(t *testing.T) *rkAPI {
	r := newRkRig(t)
	token, hash := factoryd.NewReadToken()
	if err := r.s.SetProjectTokens(context.Background(), "sf-demo-app", factoryd.ProjectTokens{ReadTokenHash: hash}); err != nil {
		t.Fatal(err)
	}
	if err := r.s.SetProjectTokens(context.Background(), "other", factoryd.ProjectTokens{ReadTokenHash: kernel.HashToken("other-token")}); err != nil {
		t.Fatal(err)
	}
	return &rkAPI{rkRig: r, h: rkRoute(factoryd.ProjectReleaseHandler(r.s, r.s, func() time.Time { return r.now })), token: token}
}

func rkRoute(h http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /projects/{name}/release", h)
	return mux
}

func rkGet(h http.Handler, path, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

type rkFailingProjects struct{ factoryd.ProjectReader }

func (rkFailingProjects) Project(context.Context, string) (kernel.Project, bool, error) {
	return kernel.Project{}, false, errors.New("db down")
}

// rkFailingGroups fails the read of the open groups.
type rkFailingGroups struct{ factoryd.ReleaseReader }

func (rkFailingGroups) OpenGroups(context.Context) (map[string][]factoryd.Group, error) {
	return nil, errors.New("db down")
}

// rkFailingAsks fails the record of an ask.
type rkFailingAsks struct{ factoryd.ReleaseReader }

func (rkFailingAsks) RecordReleaseAsk(context.Context, string, string, bool, time.Time) error {
	return errors.New("db down")
}

func TestTheReleaseEndpointChecksTheProjectsToken(t *testing.T) {
	a := newRkAPI(t)
	wrong := a.token[:63] + "0"
	if wrong == a.token {
		wrong = a.token[:63] + "1"
	}
	const path = "/projects/sf-demo-app/release?commit=abc1234"
	for name, tc := range map[string]struct {
		path, token string
		code        int
	}{
		"no bearer":         {path, "", http.StatusUnauthorized},
		"wrong token":       {path, wrong, http.StatusUnauthorized},
		"another project's": {path, "other-token", http.StatusUnauthorized},
		"unknown project":   {"/projects/nope/release?commit=abc1234", a.token, http.StatusUnauthorized},
		"no commit":         {"/projects/sf-demo-app/release", a.token, http.StatusBadRequest},
		"bad commit":        {"/projects/sf-demo-app/release?commit=xyz", a.token, http.StatusBadRequest},
		"upper-case commit": {"/projects/sf-demo-app/release?commit=ABC1234", a.token, http.StatusBadRequest},
		"own token":         {path, a.token, http.StatusOK},
	} {
		if rec := rkGet(a.h, tc.path, tc.token); rec.Code != tc.code {
			t.Errorf("%s: %d, want %d: %s", name, rec.Code, tc.code, rec.Body)
		}
	}
	rows, err := a.s.Releases(context.Background())
	if err != nil || len(rows) != 1 {
		t.Errorf("%d release rows, %v; want only the one 200's", len(rows), err)
	}

	failing := rkRoute(factoryd.ProjectReleaseHandler(rkFailingProjects{}, a.s, time.Now))
	if rec := rkGet(failing, path, a.token); rec.Code != 500 || !strings.Contains(rec.Body.String(), "cannot read the project") {
		t.Errorf("failing project read: %d %q", rec.Code, rec.Body)
	}
	noGroups := rkRoute(factoryd.ProjectReleaseHandler(a.s, rkFailingGroups{a.s}, time.Now))
	if rec := rkGet(noGroups, path, a.token); rec.Code != 500 || !strings.Contains(rec.Body.String(), "cannot read the hold") {
		t.Errorf("failing hold read: %d %q", rec.Code, rec.Body)
	}
}

// The answer says whether the commit is held and why, records the ask and
// the commit told held, and lets a Deploy now's commit through.
func TestTheReleaseEndpointAnswersWhetherACommitIsHeld(t *testing.T) {
	ctx := context.Background()
	a := newRkAPI(t)
	ask := func(commit string) string {
		t.Helper()
		rec := rkGet(a.h, "/projects/sf-demo-app/release?commit="+commit, a.token)
		if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/json" || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%d %v", rec.Code, rec.Header())
		}
		return strings.TrimSpace(rec.Body.String())
	}
	a.now = rkAt(9, 0)

	if got := ask("abc1234"); got != `{"held":false}` {
		t.Errorf("no plan open: %s", got)
	}
	if r := a.row(rkDemo); !r.AsksAt.Equal(rkAt(9, 0)) || r.ToldHeld != "" {
		t.Errorf("row after a free ask: %+v", r)
	}

	a.openPlan(rkDemo, "p1", 12, rkAt(9, 30))
	a.openPlan(rkOther, "p9", 99, rkAt(9, 30))
	if got := ask("abc1234"); got != `{"held":true,"reason":"plan #12 is open on main"}` {
		t.Errorf("one plan: %s", got)
	}
	if r := a.row(rkDemo); r.ToldHeld != "abc1234" {
		t.Errorf("ToldHeld %q, want abc1234", r.ToldHeld)
	}

	a.openPlan(rkDemo, "p2", 15, rkAt(9, 40))
	if got := ask("abc1234"); got != `{"held":true,"reason":"plans #12 and #15 are open on main"}` {
		t.Errorf("two plans: %s", got)
	}

	if err := a.s.SetDeployNow(ctx, rkDemo, "abc1234", rkAt(9, 50), kernel.Event{}); err != nil {
		t.Fatal(err)
	}
	if got := ask("abc1234"); got != `{"held":false}` {
		t.Errorf("deploy-now commit: %s", got)
	}
	if got := a.row(rkDemo).ToldHeld; got != "abc1234" {
		t.Errorf("ToldHeld %q after a released ask, want it left", got)
	}
	if got := ask("def5678"); got != `{"held":true,"reason":"plans #12 and #15 are open on main"}` {
		t.Errorf("other commit: %s", got)
	}
	if got := a.row(rkDemo).ToldHeld; got != "def5678" {
		t.Errorf("ToldHeld %q, want def5678", got)
	}

	a.closePlan(rkDemo, "p1", rkAt(10, 0))
	a.closePlan(rkDemo, "p2", rkAt(10, 0))
	if got := ask("abc1234"); got != `{"held":false}` {
		t.Errorf("plan in another repository: %s", got)
	}

	failing := rkRoute(factoryd.ProjectReleaseHandler(a.s, rkFailingAsks{a.s}, time.Now))
	rec := rkGet(failing, "/projects/sf-demo-app/release?commit=abc1234", a.token)
	if got := strings.TrimSpace(rec.Body.String()); rec.Code != 200 || got != `{"held":false}` {
		t.Errorf("failed record: %d %s", rec.Code, got)
	}
}
