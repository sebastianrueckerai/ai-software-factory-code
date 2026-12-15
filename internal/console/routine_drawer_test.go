package console

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

const bumpKey = "ai-software-factory-code/weekly-bump"

func getPage(r *rig, ck *http.Cookie, path string) *httptest.ResponseRecorder {
	return r.do(httptest.NewRequest(http.MethodGet, path, nil), ck)
}

// The routine's drawer is its project's writers', as a card's drawer
// is; a reader's ghost has no door to it. A routine or a project there
// is none of is 404.
func TestRoutineDrawerNeedsAMember(t *testing.T) {
	r := newRig(t)
	r.routines.views = []factoryd.RoutineView{weeklyBump()}
	const path = "/routines/" + bumpKey + "/drawer"

	ak, _ := r.readerOfCode(t, "anna")
	if rec := getPage(r, ak, path); rec.Code != http.StatusForbidden {
		t.Fatalf("anna, who does not write the project, = %d:\n%s", rec.Code, rec.Body)
	}
	if g := ghostIn(t, col(t, getPage(r, ak, codeBoard).Body.String(), "Queued"), "weekly-bump"); strings.Contains(g, "data-routine") || strings.Contains(g, "<button") {
		t.Fatalf("a reader's ghost opens a drawer:\n%s", g)
	}

	ck, _ := r.as(t, "sebastian")
	if rec := getPage(r, ck, path); rec.Code != http.StatusOK {
		t.Fatalf("a writer = %d:\n%s", rec.Code, rec.Body)
	}
	for _, p := range []string{"/routines/ai-software-factory-code/nightly/drawer", "/routines/nowhere/weekly-bump/drawer"} {
		if rec := getPage(r, ck, p); rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s = %d", p, rec.Code)
		}
	}
}
