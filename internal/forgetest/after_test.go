package forgetest_test

import (
	"net/http"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
)

// After runs once the fake has answered, with the status it answered, and
// only for the requests its pattern matches.
func TestAfterRunsWithTheStatusTheFakeAnswered(t *testing.T) {
	f := forgetest.New(t)
	var got []string
	f.After("GET /api/v1/{what}", func(r *http.Request, status int) {
		got = append(got, r.URL.Path+" "+http.StatusText(status))
	})
	call(t, f, http.MethodGet, "/api/v1/version", nil)
	call(t, f, http.MethodGet, "/api/v1/nothing", nil)
	call(t, f, http.MethodGet, "/api/v1/nothing/more", nil)
	want := []string{"/api/v1/version OK", "/api/v1/nothing Not Found"}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("after calls = %q, want %q", got, want)
	}
}
