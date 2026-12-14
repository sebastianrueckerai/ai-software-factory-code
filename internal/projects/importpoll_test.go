package projects_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// pollRig is the registerRig whose reconcile loop polls the import rows
// against the infra repository sf/infra, a second fake Forgejo.
type pollRig struct {
	*registerRig
	infra *forgetest.Forgejo
}

func newPollRig(t *testing.T) *pollRig {
	t.Helper()
	r := newRegisterRig(t, "importpoll", registerDemoFile(""))
	r.exec(t, "TRUNCATE project_mirrors")
	r.store.SetSealKey([]byte("0123456789abcdef0123456789abcdef"))
	infra := forgetest.New(t)
	infra.AddRepo("sf/infra", map[string]string{"factory/projects/merged.yaml": "x\n", "factory/projects/loading.yaml": "x\n"})
	infra.AddUser("config-reader", "pw")
	infra.AddToken("config-tok", "config-reader")
	infra.Grant("sf/infra", "config-reader", "read")
	r.reg.Mirrors = r.store
	r.reg.Infra = &factoryd.ForgejoConfig{Forgejo: &forge.Forgejo{BaseURL: infra.URL}, Token: "config-tok", Repo: kernel.Repo{Owner: "sf", Name: "infra"}, Branch: "main", Dir: "factory"}
	return &pollRig{r, infra}
}

// pull opens a pull request of sf/infra in state: open, closed, or merged.
func (r *pollRig) pull(state string) int64 {
	branch := fmt.Sprintf("branch-%d", len(r.infra.Branches("sf/infra")))
	r.infra.Commit("sf/infra", branch, "change", map[string]string{branch: "x\n"})
	is := r.infra.AddPull("sf/infra", "", branch, "main", "factory-agent", "filing")
	r.infra.Edit(func() {
		if state != "open" {
			is.State = "closed"
		}
		is.Pull.Merged = state == "merged"
	})
	return is.Number
}

// put stores each row.
func (r *pollRig) put(t *testing.T, rows ...factoryd.Mirror) {
	t.Helper()
	for _, m := range rows {
		if err := r.store.PutMirror(t.Context(), m); err != nil {
			t.Fatal(err)
		}
	}
}

// poll runs the reconcile loop until the log says last, then stops it.
func (r *pollRig) poll(t *testing.T, last string) {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.reg.ReconcileLoop(ctx, func() int64 { return 1 }, time.Hour, time.Hour)
	}()
	clusterEventually(t, "the poll's last line", func() bool { return strings.Contains(r.log.String(), last) })
	stop()
	<-done
}

// reads are the infra repository's reads, by path.
func (r *pollRig) reads() []string {
	var out []string
	for _, c := range r.infra.Calls("GET") {
		if strings.HasPrefix(c, "GET /api/v1/repos/sf/infra/") {
			out = append(out, c)
		}
	}
	return out
}

// wantRows fails unless each of the projects' import rows is there (kept),
// or unless none is.
func (r *pollRig) wantRows(t *testing.T, kept bool, projects ...string) {
	t.Helper()
	for _, p := range projects {
		if _, ok, err := r.store.Mirror(t.Context(), p, factoryd.MirrorImport); err != nil || ok != kept {
			t.Errorf("%s's import row kept %v, %v; want %v", p, ok, err, kept)
		}
	}
}

// The poll reads the infra pull request each import row records. A closed
// unmerged one deletes the row and its token. An open one, or one Forgejo does
// not answer for, keeps it.
func TestPollDeletesImportsOfClosedFilings(t *testing.T) {
	r := newPollRig(t)
	closed, open, merged, unread := r.pull("closed"), r.pull("open"), r.pull("merged"), r.pull("closed")
	r.infra.Fail(fmt.Sprintf("GET /api/v1/repos/sf/infra/pulls/%d", unread), 500, "boom")
	r.put(t,
		factoryd.Mirror{Project: "closed", Direction: factoryd.MirrorImport, Remote: "acme/closed", Token: "ghp_cl0sedT0ken", State: "pending", PR: closed},
		factoryd.Mirror{Project: "closed", Direction: factoryd.MirrorExport, Remote: "acme/closed", Username: "u", Token: "ghp-exp0rt", State: "created"},
		factoryd.Mirror{Project: "open", Direction: factoryd.MirrorImport, Remote: "acme/open", Token: "ghp_0penT0ken", State: "pending", PR: open},
		factoryd.Mirror{Project: "merged", Direction: factoryd.MirrorImport, Remote: "acme/merged", State: "pending", PR: merged},
		factoryd.Mirror{Project: "unread", Direction: factoryd.MirrorImport, Remote: "acme/unread", State: "pending", PR: unread},
		factoryd.Mirror{Project: "unlinked", Direction: factoryd.MirrorImport, Remote: "acme/unlinked", State: "pending"},
		factoryd.Mirror{Project: "ai-software-factory-code", Direction: factoryd.MirrorImport, Remote: "acme/filed", State: "pending", PR: closed},
		factoryd.Mirror{Project: "done", Direction: factoryd.MirrorImport, Remote: "acme/done", State: "imported 2026-10-01 10:00 UTC", PR: closed},
	)
	unreadLine := fmt.Sprintf("project unread: import row of github.com/acme/unread kept: sf/infra#%d unread: ", unread)
	r.poll(t, unreadLine)

	r.wantRows(t, false, "closed")
	r.wantRows(t, true, "open", "merged", "unread", "unlinked", "ai-software-factory-code", "done")
	if _, ok, _ := r.store.Mirror(t.Context(), "closed", factoryd.MirrorExport); !ok {
		t.Error("the closed project's export row went with its import row")
	}
	const base = "GET /api/v1/repos/sf/infra/"
	want := []string{
		fmt.Sprintf("%spulls/%d token config-tok", base, closed),
		fmt.Sprintf("%spulls/%d token config-tok", base, merged), base + "contents/factory/projects/merged.yaml token config-tok",
		fmt.Sprintf("%spulls/%d token config-tok", base, open),
		fmt.Sprintf("%spulls/%d token config-tok", base, unread),
	}
	if got := r.reads(); !slices.Equal(got, want) {
		t.Errorf("Forgejo reads %q, want %q", got, want)
	}
	lines := []string{fmt.Sprintf("project closed: import row of github.com/acme/closed deleted: sf/infra#%d closed unmerged\n", closed),
		"project unlinked: import row of github.com/acme/unlinked kept: it records no pull request on sf/infra, so none tells its filing merged or closed\n", unreadLine}
	for _, line := range lines {
		if !strings.Contains(r.log.String(), line) {
			t.Errorf("log lacks %q", line)
		}
	}
	if strings.Count(r.log.String(), "import row") != 3 || strings.Contains(r.log.String(), "T0ken") || strings.Contains(r.log.String(), "exp0rt") {
		t.Fatalf("log:\n%s\nwant only the lines %q, no token", r.log, lines)
	}
}

// A filing whose pull request merged but whose file main no longer holds was
// undone, so the poll deletes its import row. A merged filing whose file main
// holds keeps its row.
func TestPollDeletesImportsOfUndoneFilings(t *testing.T) {
	r := newPollRig(t)
	undone, cut, loading, unreadable := r.pull("merged"), r.pull("merged"), r.pull("merged"), r.pull("merged")
	r.infra.Fail("GET /api/v1/repos/sf/infra/contents/factory/projects/unreadable.yaml", 500, "boom")
	r.put(t,
		factoryd.Mirror{Project: "undone", Direction: factoryd.MirrorImport, Remote: "acme/undone", Token: "ghp_und0neT0ken", State: "pending", PR: undone},
		factoryd.Mirror{Project: "cut", Direction: factoryd.MirrorImport, Remote: "acme/cut", Token: "ghp_cutT0ken", State: "copying since 2026-10-01 10:00 UTC", PR: cut},
		factoryd.Mirror{Project: "loading", Direction: factoryd.MirrorImport, Remote: "acme/loading", Token: "ghp_l0adingT0ken", State: "pending", PR: loading},
		factoryd.Mirror{Project: "unreadable", Direction: factoryd.MirrorImport, Remote: "acme/unreadable", State: "pending", PR: unreadable},
	)
	unreadableLine := "project unreadable: import row of github.com/acme/unreadable kept: sf/infra main's projects/unreadable.yaml unread: "
	r.poll(t, unreadableLine)

	r.wantRows(t, false, "undone", "cut")
	r.wantRows(t, true, "loading", "unreadable")
	const base = "GET /api/v1/repos/sf/infra/"
	pull := func(n int64) string { return fmt.Sprintf("%spulls/%d token config-tok", base, n) }
	file := func(name string) string { return base + "contents/factory/projects/" + name + ".yaml token config-tok" }
	want := []string{pull(cut), file("cut"), pull(loading), file("loading"), pull(undone), file("undone"), pull(unreadable), file("unreadable")}
	if got := r.reads(); !slices.Equal(got, want) {
		t.Errorf("Forgejo reads %q, want %q", got, want)
	}
	lines := []string{
		fmt.Sprintf("project cut: import row of github.com/acme/cut deleted: sf/infra#%d merged, and main no longer holds projects/cut.yaml\n", cut),
		fmt.Sprintf("project undone: import row of github.com/acme/undone deleted: sf/infra#%d merged, and main no longer holds projects/undone.yaml\n", undone),
		unreadableLine}
	for _, line := range lines {
		if !strings.Contains(r.log.String(), line) {
			t.Errorf("log lacks %q", line)
		}
	}
	if strings.Count(r.log.String(), "import row") != 3 || strings.Contains(r.log.String(), "T0ken") {
		t.Fatalf("log:\n%s\nwant only the lines %q, no token", r.log, lines)
	}
}
