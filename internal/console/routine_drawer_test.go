package console

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

const bumpKey = "ai-software-factory-code/weekly-bump"

func getPage(r *rig, ck *http.Cookie, path string) *httptest.ResponseRecorder {
	return r.do(httptest.NewRequest(http.MethodGet, path, nil), ck)
}

// The routine's drawer opens for its project's writer; a routine or a project
// there is none of is 404.
func TestRoutineDrawerOpensItsRoutineAlone(t *testing.T) {
	r := newRig(t)
	r.routines.views = []factoryd.RoutineView{weeklyBump()}
	const path = "/routines/" + bumpKey + "/drawer"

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
