package console

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// The console's half of a filing with a GitHub import: the import row waits as pending with the
// infra pull request that files it. When that pull request closes unmerged, the panel shows it
// failed and leaves the row to the registrar's poll, which deletes it.
func TestImportRowRecordsFilingPR(t *testing.T) {
	s := newStatusRig(t)
	s.c.cfg.CheckProject = func(context.Context, string, []byte) ([]string, error) { return nil, nil }

	form := linkshortForm(s.csrf)
	form.Set("source", "acme/app")
	form.Set("token", ghToken)
	if rec := s.do(post("/projects", form), s.ck); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /projects = %d: %s", rec.Code, rec.Body.String())
	}
	want := factoryd.Mirror{Project: "linkshort", Direction: factoryd.MirrorImport, Remote: "acme/app", Token: ghToken, State: "pending", PR: 12}
	if got := s.mirrors.rows["linkshort import"]; got != want {
		t.Fatalf("import row after the filing %+v, want %+v", got, want)
	}
	if names, _, _ := steps(s.status(t)); !slices.Contains(names, "Imported from GitHub") {
		t.Errorf("panel steps %q, want the GitHub import step while the row waits pending", names)
	}

	s.infra.set(map[string]any{"number": 12, "state": "closed", "merged": false,
		"html_url": "https://git.example/sf/infra/pulls/12", "user": map[string]any{"login": "sebastian"}})
	body := s.status(t)
	_, states, _ := steps(body)
	if states[0] != stepFailed {
		t.Errorf("pull request step = %q, want failed", states[0])
	}
	if len(s.mirrors.deletes) != 0 {
		t.Errorf("DeleteMirror calls %q, want none: the registrar's poll deletes the row by the pull request it records", s.mirrors.deletes)
	}
	if got := s.mirrors.rows["linkshort import"]; got != want {
		t.Errorf("import row after the panel's read %+v, want %+v", got, want)
	}
}
