package forge_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

var mirrorStores atomic.Int32

func newMirrorStore(t *testing.T) *factoryd.PGStore {
	t.Helper()
	pg, err := factoryd.OpenStore(context.Background(), schematest.Scratch(t, fmt.Sprintf("mr%d", mirrorStores.Add(1))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pg.Close() })
	pg.SetSealKey([]byte("0123456789abcdef0123456789abcdef"))
	return pg
}

func exportRow(project, remote, token string) factoryd.Mirror {
	return factoryd.Mirror{Project: project, Direction: factoryd.MirrorExport, Remote: remote, Username: "u", Token: token, State: "created"}
}

func TestMirrorRowIsStoredWithItsDefaultsAndNoTokenOnPlainRead(t *testing.T) {
	ctx, pg := context.Background(), newMirrorStore(t)
	if err := pg.PutMirror(ctx, exportRow("demo-app", "acme/app", "ghp-s3cret")); err != nil {
		t.Fatal(err)
	}
	want := exportRow("demo-app", "acme/app", "ghp-s3cret")
	want.Mode = factoryd.ModeMirror
	withToken, ok, err := pg.MirrorToken(ctx, "demo-app", factoryd.MirrorExport)
	if err != nil || !ok || withToken.Since.IsZero() {
		t.Fatalf("MirrorToken = %+v, %v, %v", withToken, ok, err)
	}
	since := withToken.Since
	withToken.Since = time.Time{}
	if withToken != want {
		t.Errorf("MirrorToken = %+v, want %+v", withToken, want)
	}
	plain, ok, err := pg.Mirror(ctx, "demo-app", factoryd.MirrorExport)
	if err != nil || !ok || plain.Token != "" || plain.Since != since {
		t.Errorf("Mirror = %+v, %v, %v, want the row without its token", plain, ok, err)
	}
	if _, ok, err := pg.Mirror(ctx, "demo-app", factoryd.MirrorImport); ok || err != nil {
		t.Errorf("import of demo-app = %v, %v, want none", ok, err)
	}
}

func TestMirrorTokenIsSealedAtRestAndBoundToItsProject(t *testing.T) {
	ctx, pg := context.Background(), newMirrorStore(t)
	const token = "ghp_s3aledAtRest"
	if err := pg.PutMirror(ctx, exportRow("demo-app", "acme/app", token)); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := pg.DB().QueryRow(`SELECT token FROM project_mirrors WHERE project = 'demo-app'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored == "" || stored == token || strings.Contains(stored, token) {
		t.Fatalf("stored token = %q, want it sealed", stored)
	}
	if _, err := pg.DB().Exec(`UPDATE project_mirrors SET project = 'linkshort' WHERE project = 'demo-app'`); err != nil {
		t.Fatal(err)
	}
	_, _, err := pg.MirrorToken(ctx, "linkshort", factoryd.MirrorExport)
	if err == nil || !strings.Contains(err.Error(), "linkshort") || !strings.Contains(err.Error(), "does not decrypt") {
		t.Fatalf("a token moved to another project opens: %v", err)
	}
	if err := pg.SetMirrorToken(ctx, "linkshort", factoryd.MirrorExport, "ghp-r3placed"); err != nil {
		t.Fatal(err)
	}
	m, _, err := pg.MirrorToken(ctx, "linkshort", factoryd.MirrorExport)
	if err != nil || m.Token != "ghp-r3placed" {
		t.Fatalf("replaced token = %q, %v", m.Token, err)
	}
	if err := pg.DB().QueryRow(`SELECT token FROM project_mirrors WHERE project = 'linkshort'`).Scan(&stored); err != nil || strings.Contains(stored, "ghp-r3placed") {
		t.Errorf("replaced token stored as %q, %v", stored, err)
	}
	pg.SetSealKey([]byte("another-32-byte-key-another-key!"))
	if _, _, err := pg.MirrorToken(ctx, "linkshort", factoryd.MirrorExport); err == nil || !strings.Contains(err.Error(), "does not decrypt") || !strings.Contains(err.Error(), "linkshort") {
		t.Errorf("a token under another key opens: %v", err)
	}
}

func TestMirrorTokenNeedsASealKey(t *testing.T) {
	ctx, pg := context.Background(), newMirrorStore(t)
	if err := pg.PutMirror(ctx, exportRow("linkshort", "acme/app", "ghp-t")); err != nil {
		t.Fatal(err)
	}
	pg.SetSealKey(nil)
	err := pg.PutMirror(ctx, exportRow("demo-app", "acme/app", "ghp-t"))
	if err == nil || !strings.Contains(err.Error(), "demo-app") || !strings.Contains(err.Error(), "seal key is not set") {
		t.Errorf("PutMirror without a key: %v", err)
	}
	if _, ok, _ := pg.Mirror(ctx, "demo-app", factoryd.MirrorExport); ok {
		t.Error("a row was stored without a key")
	}
	err = pg.SetMirrorToken(ctx, "linkshort", factoryd.MirrorExport, "ghp-new")
	if err == nil || !strings.Contains(err.Error(), "linkshort") || !strings.Contains(err.Error(), "seal key is not set") {
		t.Errorf("SetMirrorToken without a key: %v", err)
	}
	if _, _, err := pg.MirrorToken(ctx, "linkshort", factoryd.MirrorExport); err == nil || !strings.Contains(err.Error(), "seal key is not set") {
		t.Errorf("MirrorToken without a key: %v", err)
	}
	if _, ok, err := pg.Mirror(ctx, "linkshort", factoryd.MirrorExport); !ok || err != nil {
		t.Errorf("the plain read needs no key: %v %v", ok, err)
	}
}

func TestSetSealKeyBesideTheSealAndOpenReads(t *testing.T) {
	ctx, pg := context.Background(), newMirrorStore(t)
	if err := pg.PutMirror(ctx, exportRow("demo-app", "acme/app", "ghp_t0ken")); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 30 {
			pg.SetSealKey([]byte("0123456789abcdef0123456789abcdef"))
		}
	}()
	go func() {
		defer wg.Done()
		for range 30 {
			pg.MirrorToken(ctx, "demo-app", factoryd.MirrorExport)
			pg.PutMirror(ctx, exportRow("demo-app", "acme/app", "ghp_t0ken"))
		}
	}()
	wg.Wait()
}

func TestMirrorStateAndSyncSurviveAPutOfTheSameRemoteAndModeAndResetOnAnother(t *testing.T) {
	ctx, pg := context.Background(), newMirrorStore(t)
	row := exportRow("demo-app", "acme/app", "ghp-s3cret")
	if err := pg.PutMirror(ctx, row); err != nil {
		t.Fatal(err)
	}
	first, _, _ := pg.Mirror(ctx, "demo-app", factoryd.MirrorExport)
	last := time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC)
	if err := errors.Join(pg.SetMirrorState(ctx, "demo-app", factoryd.MirrorExport, "failed: auth", "auth", last),
		pg.SetMirrorSynced(ctx, "demo-app", "abc123", "nothing to sync.")); err != nil {
		t.Fatal(err)
	}
	m, _, _ := pg.Mirror(ctx, "demo-app", factoryd.MirrorExport)
	if m.State != "failed: auth" || m.LastError != "auth" || !m.LastUpdate.Equal(last) || m.Synced != "abc123" || m.SyncResult != "nothing to sync." {
		t.Fatalf("row = %+v", m)
	}

	row.Token, row.Username = "ghp-w1der", "w"
	if err := pg.PutMirror(ctx, row); err != nil {
		t.Fatal(err)
	}
	m, _, _ = pg.MirrorToken(ctx, "demo-app", factoryd.MirrorExport)
	if m.Token != "ghp-w1der" || m.Username != "w" || m.State != "created" || m.LastError != "" || !m.LastUpdate.IsZero() ||
		m.Synced != "abc123" || m.SyncResult != "nothing to sync." || !m.Since.Equal(first.Since) {
		t.Errorf("after a put of the same remote and mode: %+v", m)
	}

	row.Mode = factoryd.ModePullRequests
	if err := pg.PutMirror(ctx, row); err != nil {
		t.Fatal(err)
	}
	m, _, _ = pg.Mirror(ctx, "demo-app", factoryd.MirrorExport)
	if m.Mode != factoryd.ModePullRequests || m.Synced != "" || m.SyncResult != "" || !m.Since.After(first.Since) {
		t.Errorf("after a put of another mode: %+v", m)
	}

	row.Remote = "acme/other"
	if err := pg.PutMirror(ctx, row); err != nil {
		t.Fatal(err)
	}
	if m, _, _ = pg.Mirror(ctx, "demo-app", factoryd.MirrorExport); m.Remote != "acme/other" || m.Synced != "" {
		t.Errorf("after a put of another remote: %+v", m)
	}

	if err := pg.DeleteMirror(ctx, "demo-app", factoryd.MirrorExport); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := pg.Mirror(ctx, "demo-app", factoryd.MirrorExport); ok || err != nil {
		t.Errorf("after the delete: %v %v", ok, err)
	}
	if err := pg.DeleteMirror(ctx, "demo-app", factoryd.MirrorExport); err != nil {
		t.Errorf("the delete of a missing row: %v", err)
	}
}

func TestImportRowMayHaveNoTokenAnExportMayNot(t *testing.T) {
	ctx, pg := context.Background(), newMirrorStore(t)
	imp := factoryd.Mirror{Project: "linkshort", Direction: factoryd.MirrorImport, Remote: "acme/app", Token: "ghp-s3cret", State: "pending"}
	if err := pg.PutMirror(ctx, imp); err != nil {
		t.Fatal(err)
	}
	if err := pg.SetMirrorToken(ctx, "linkshort", factoryd.MirrorImport, ""); err != nil {
		t.Fatal(err)
	}
	m, ok, err := pg.MirrorToken(ctx, "linkshort", factoryd.MirrorImport)
	if err != nil || !ok || m.Token != "" || m.Mode != factoryd.ModeMirror || m.State != "pending" {
		t.Errorf("import after its token is forgotten = %+v, %v, %v", m, ok, err)
	}
	if err := pg.PutMirror(ctx, factoryd.Mirror{Project: "public", Direction: factoryd.MirrorImport, Remote: "acme/public", State: "pending"}); err != nil {
		t.Errorf("a public import has no token: %v", err)
	}
	if err := pg.PutMirror(ctx, factoryd.Mirror{Project: "demo-app", Direction: factoryd.MirrorExport, Remote: "acme/app", Username: "u", State: "created"}); err == nil {
		t.Error("an export with no token was stored")
	}
	if _, ok, _ := pg.Mirror(ctx, "demo-app", factoryd.MirrorExport); ok {
		t.Error("the tokenless export has a row")
	}
}

func TestWaitingImportsAreTheUnimportedOnesOfProjectsWithoutAFile(t *testing.T) {
	ctx, pg := context.Background(), newMirrorStore(t)
	for _, m := range []factoryd.Mirror{
		{Project: "b-wait", State: "pending"}, {Project: "a-copying", State: "copying"}, {Project: "c-done", State: "imported main"},
		{Project: "d-filed", State: "failed: x"},
	} {
		m.Direction, m.Remote = factoryd.MirrorImport, "acme/"+m.Project
		if err := pg.PutMirror(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	if err := pg.PutMirror(ctx, exportRow("e-export", "acme/e", "ghp-e")); err != nil {
		t.Fatal(err)
	}
	if err := pg.SetImportPR(ctx, "b-wait", 12); err != nil {
		t.Fatal(err)
	}
	got, err := pg.WaitingImports(ctx, []string{"d-filed"})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, m := range got {
		names = append(names, fmt.Sprintf("%s %s %s %d [%s]", m.Project, m.Direction, m.State, m.PR, m.Token))
	}
	want := "[a-copying import copying 0 [] b-wait import pending 12 []]"
	if fmt.Sprint(names) != want {
		t.Errorf("waiting imports = %v, want %s", names, want)
	}
	if err := pg.SetImportPR(ctx, "nobody", 3); err == nil {
		t.Error("SetImportPR of a missing import row succeeded")
	}
	if err := pg.SetImportPR(ctx, "e-export", 3); err == nil {
		t.Error("SetImportPR took an export row")
	}
}

func TestDeleteImportOnlyWhileItsPullRequestStillFilesIt(t *testing.T) {
	ctx, pg := context.Background(), newMirrorStore(t)
	if err := pg.PutMirror(ctx, factoryd.Mirror{Project: "linkshort", Direction: factoryd.MirrorImport, Remote: "acme/app", Token: "ghp-t", State: "pending"}); err != nil {
		t.Fatal(err)
	}
	if err := pg.SetImportPR(ctx, "linkshort", 4); err != nil {
		t.Fatal(err)
	}
	if err := pg.DeleteImport(ctx, "linkshort", 5); err == nil {
		t.Error("an import row was deleted by another pull request's number")
	}
	if _, ok, _ := pg.Mirror(ctx, "linkshort", factoryd.MirrorImport); !ok {
		t.Fatal("the row went")
	}
	if err := pg.DeleteImport(ctx, "linkshort", 4); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := pg.Mirror(ctx, "linkshort", factoryd.MirrorImport); ok {
		t.Error("the row stands after its delete")
	}
}

func TestGitHubCardsAreTheDoneCardsWithAPullRequestSinceTheSinceTimeWithoutAClosedGitHubPull(t *testing.T) {
	ctx, pg := context.Background(), newMirrorStore(t)
	const repo = "demo-app/demo-app"
	file := func(id, repository string, pr int64, state string) {
		t.Helper()
		if err := pg.CreateTask(ctx, factoryd.Task{ID: id, Kind: "agent", Status: "in-review", Repository: repository, Objective: id, Track: "direct"}); err != nil {
			t.Fatal(err)
		}
		if pr > 0 {
			if err := pg.SetTaskPR(ctx, id, pr); err != nil {
				t.Fatal(err)
			}
		}
		if err := pg.TransitionTask(ctx, id, []string{"in-review"}, "done"); err != nil {
			t.Fatal(err)
		}
		if state != "" {
			if err := pg.SetGitHubPR(ctx, id, 1, "u", state); err != nil {
				t.Fatal(err)
			}
		}
	}
	since := time.Now().Add(-time.Minute)
	file("t-fresh", repo, 1, "")
	file("t-open", repo, 2, "open")
	file("t-merged", repo, 3, "merged")
	file("t-nopr", repo, 0, "")
	file("t-other", "linkshort/linkshort", 4, "")
	cards, err := pg.GitHubCards(ctx, repo, since)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, c := range cards {
		ids = append(ids, c.ID)
	}
	if fmt.Sprint(ids) != "[t-fresh t-open]" {
		t.Errorf("cards = %v, want [t-fresh t-open]", ids)
	}
	if cards, err := pg.GitHubCards(ctx, repo, time.Now().Add(time.Minute)); err != nil || len(cards) != 0 {
		t.Errorf("cards of the future = %v, %v", cards, err)
	}
	if err := pg.SetGitHubPR(ctx, "t-missing", 1, "u", "open"); err == nil {
		t.Error("SetGitHubPR of a missing card succeeded")
	}
}

func TestClearGitHubFailuresGivesFailedCardsWithoutAPullRequestOneMoreTry(t *testing.T) {
	ctx, pg := context.Background(), newMirrorStore(t)
	const failed = "failed: GitHub refused the pull request: GitHub answered 422 Validation Failed"
	for _, c := range []struct {
		id, repo string
		pr       int64
		state    string
	}{{"t-f", "demo-app/demo-app", 0, failed}, {"t-o", "demo-app/demo-app", 4, "open"}, {"t-x", "linkshort/linkshort", 0, failed}, {"t-fpr", "demo-app/demo-app", 5, failed}} {
		if err := pg.CreateTask(ctx, factoryd.Task{ID: c.id, Kind: "agent", Status: "in-review", Repository: c.repo, Objective: c.id, Track: "direct"}); err != nil {
			t.Fatal(err)
		}
		if err := pg.SetGitHubPR(ctx, c.id, c.pr, "", c.state); err != nil {
			t.Fatal(err)
		}
	}
	if err := pg.ClearGitHubFailures(ctx, "demo-app/demo-app"); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"t-f": "", "t-o": "open", "t-x": failed, "t-fpr": failed} {
		if k, _, _ := pg.Task(ctx, id); k.GitHubPRState != want {
			t.Errorf("%s state = %q, want %q", id, k.GitHubPRState, want)
		}
	}
}

func TestGitHubAddressIsTheHTTPSCloneURL(t *testing.T) {
	if got := factoryd.GitHubAddress("acme/app"); got != "https://github.com/acme/app.git" {
		t.Errorf("address = %q", got)
	}
}

func TestImportRowFiledByItsPullRequestIsPutAgainDeletedOnlyByItsNumberAndNamedWhenMissing(t *testing.T) {
	ctx, pg := context.Background(), newMirrorStore(t)
	imp := factoryd.Mirror{Project: "linkshort", Direction: factoryd.MirrorImport, Remote: "acme/app", Token: "ghp-t", State: "pending"}
	if err := pg.PutMirror(ctx, imp); err != nil {
		t.Fatal(err)
	}
	if err := pg.SetImportPR(ctx, "linkshort", 12); err != nil {
		t.Fatal(err)
	}
	if m, _, _ := pg.MirrorToken(ctx, "linkshort", factoryd.MirrorImport); m.PR != 12 {
		t.Fatalf("PR = %d, want 12", m.PR)
	}
	if err := pg.PutMirror(ctx, imp); err != nil {
		t.Fatal(err)
	}
	m, ok, err := pg.MirrorToken(ctx, "linkshort", factoryd.MirrorImport)
	if err != nil || !ok || m.PR != 0 || m.Token != "ghp-t" {
		t.Errorf("row after a put again = %+v, %v, %v, want PR 0 and the token kept", m, ok, err)
	}

	if err := pg.SetImportPR(ctx, "linkshort", 12); err != nil {
		t.Fatal(err)
	}
	if err := pg.DeleteImport(ctx, "linkshort", 13); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("DeleteImport with a stale number = %v, want kernel.ErrNotFound", err)
	}
	if err := pg.SetImportPR(ctx, "nobody", 3); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("SetImportPR of a missing row = %v, want kernel.ErrNotFound", err)
	}
	if err := pg.DeleteImport(ctx, "linkshort", 12); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := pg.Mirror(ctx, "linkshort", factoryd.MirrorImport); ok {
		t.Error("the row stands after its delete")
	}
}
