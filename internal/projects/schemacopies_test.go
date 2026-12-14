package projects_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	pins "github.com/sebastianrueckerai/ai-software-factory-code"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const (
	schemaUp     = "sf/ai-software-factory-infra"
	schemaFork   = "factory-agent/ai-software-factory-infra"
	schemaCode   = "sf/ai-software-factory-code"
	schemaBuild  = "0123456789ab"
	schemaBranch = "factory/schema-" + schemaBuild
	schemaTitle  = "Schema copies for " + schemaBuild
	schemaAPI    = "/api/v1/repos/"
)

// schemaWorld is sf/ai-software-factory-infra with main's factory/ holding
// this binary's schemas, changed by the test, the code repository with its
// main line (older, mine, newer) and a commit off it (aside), and the
// copier of build 0123456789ab on its way. Forgejo refuses every merge, so
// the factory's own merge of a schema pull request fails and the pull
// request stays open; schemacards_test.go lets it through.
type schemaWorld struct {
	forge   *forgetest.Forgejo
	client  *forge.Forgejo
	copier  *factoryd.SchemaCopier
	schemas map[string][]byte
	main    map[string]string
	older   string
	mine    string
	newer   string
	aside   string
}

func newSchemaWorld(t *testing.T, change func(main map[string]string)) *schemaWorld {
	t.Helper()
	schemas, err := policy.Schemas()
	if err != nil {
		t.Fatal(err)
	}
	main := map[string]string{"factory/policy.yaml": "version: 1\n"}
	for name, b := range schemas {
		main["factory/schema/"+name] = string(b)
	}
	for name, b := range pins.ListFiles() {
		main[name] = string(b)
	}
	if change != nil {
		change(main)
	}
	f, client := newForge(t)
	f.AddUser("factory-config", "config-pw")
	f.AddToken("config-tok", "factory-config")
	f.AddRepo(schemaUp, main)
	f.Grant(schemaUp, f.BotUser, "write")
	f.Fail("POST "+schemaAPI+schemaUp+"/pulls/{n}/merge", http.StatusMethodNotAllowed, `{"message":"Not allowed to merge"}`)
	f.Grant(schemaUp, "factory-config", "read")
	f.AddRepo(schemaCode, map[string]string{"a": "1\n"})
	f.Grant(schemaCode, f.BotUser, "read")
	w := &schemaWorld{forge: f, client: client, schemas: schemas, main: main}
	w.older = f.Branch(schemaCode, "main")
	f.SetBranch(schemaCode, "side", w.older)
	w.aside = f.Commit(schemaCode, "side", "aside", map[string]string{"s": "1\n"})
	w.mine = f.Commit(schemaCode, "main", "mine", map[string]string{"b": "1\n"})
	w.newer = f.Commit(schemaCode, "main", "newer", map[string]string{"c": "1\n"})
	config := &factoryd.ForgejoConfig{Forgejo: client, Token: "config-tok", Repo: kernel.Repo{Owner: "sf", Name: "ai-software-factory-infra"}, Branch: "main", Dir: "factory"}
	w.copier = &factoryd.SchemaCopier{Forgejo: client, Config: config, Build: schemaBuild, Commit: w.mine, Code: kernel.Repo{Owner: "sf", Name: "ai-software-factory-code"}}
	return w
}

// schemaCount is how many of got equal want.
func schemaCount(got []string, want string) int {
	n := 0
	for _, g := range got {
		if g == want {
			n++
		}
	}
	return n
}

// stampCommit is the commit file's content naming commit.
func stampCommit(commit string) string { return commit + "\n" }

// reworded is the policy schema with a key this build lacks when extra,
// else with its description reworded: what another build's copy holds.
func (w *schemaWorld) reworded(t *testing.T, extra bool) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(w.schemas["policy.schema.json"], &m); err != nil {
		t.Fatal(err)
	}
	if extra {
		m["zzRemoved"] = true
	} else {
		m["description"] = "reworded by another build"
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

func (w *schemaWorld) sync(t *testing.T) {
	t.Helper()
	if err := w.copier.SyncOnce(t.Context(), 1, 0); err != nil {
		t.Fatal(err)
	}
}

// pulls are the pull requests of the configuration repository, by number.
func (w *schemaWorld) pulls() []*forgetest.Issue {
	return w.forge.Repo(schemaUp).Issues
}

// writes are the requests that changed Forgejo, with their credential.
func (w *schemaWorld) writes() []string { return w.forge.Calls() }

// changed are the paths in which the fork's branch differs from main's
// copies, sorted: what the pull request writes.
func (w *schemaWorld) changed(t *testing.T, branch string) []string {
	t.Helper()
	paths := map[string]bool{"factory/schema/commit": true}
	for path := range w.main {
		paths[path] = true
	}
	for name := range w.schemas {
		paths["factory/schema/"+name] = true
	}
	for name := range pins.ListFiles() {
		paths[name] = true
	}
	var out []string
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		got, _ := w.forge.File(schemaFork, branch, path)
		if want := w.main[path]; got != want {
			out = append(out, path)
		}
	}
	return out
}

// botFork makes the bot's fork of the configuration repository through the
// API, as the copier does, and commits files on a branch of it.
func (w *schemaWorld) botFork(t *testing.T, branch string, files map[string]string) {
	t.Helper()
	if err := w.client.EnsureFork(t.Context(), kernel.Repo{Owner: "sf", Name: "ai-software-factory-infra"}); err != nil {
		t.Fatal(err)
	}
	w.forge.Commit(schemaFork, branch, "older build", files)
}

// olderBuildPull is the bot's open schema pull request of build aaaaaaaaaaaa.
func (w *schemaWorld) olderBuildPull(t *testing.T) {
	t.Helper()
	w.botFork(t, "factory/schema-aaaaaaaaaaaa", map[string]string{"factory/schema/policy.schema.json": "{}\n"})
	w.forge.AddPull(schemaUp, schemaFork, "factory/schema-aaaaaaaaaaaa", "main", w.forge.BotUser, "Schema copies for aaaaaaaaaaaa")
}

// a stale and a missing copy: one pull request by the bot writing exactly those two files
// whole. The next boot opens none, and after a human closes it the boot after opens it again
func TestASchemaPassOpensOnePullRequestForAStaleAndAMissingCopy(t *testing.T) {
	w := newSchemaWorld(t, func(main map[string]string) {
		main["factory/schema/policy.schema.json"] = "{}\n"
		delete(main, "factory/schema/process.schema.json")
	})
	w.sync(t)

	wantFiles := []string{"factory/schema/commit", "factory/schema/policy.schema.json", "factory/schema/process.schema.json"}
	if got := w.changed(t, schemaBranch); !slices.Equal(got, wantFiles) {
		t.Fatalf("the branch changes %v, want %v", got, wantFiles)
	}
	for _, name := range []string{"policy.schema.json", "process.schema.json"} {
		if got, _ := w.forge.File(schemaFork, schemaBranch, "factory/schema/"+name); got != string(w.schemas[name]) {
			t.Errorf("%s is not written whole", name)
		}
	}
	if got, _ := w.forge.File(schemaFork, schemaBranch, "factory/schema/commit"); got != stampCommit(w.mine) {
		t.Errorf("the commit file holds %q, want this build's commit", got)
	}
	body := "Main's copies of these files, the generated schemas and the upstream lists, differ from what the factory's build 0123456789ab carries. This pull request writes them whole:\n\n" +
		"- `factory/schema/policy.schema.json`: differs\n" +
		"- `factory/schema/process.schema.json`: missing\n\n" +
		"`factory/schema/commit` names the build's commit " + w.mine + ": a later build writes over these copies, an older one leaves them.\n\n" +
		"The factory merges it itself once Forgejo reports it mergeable, no check of its head fails or is still running, and it changes only these files, each to the build's bytes. " +
		"Otherwise a card asks a human to merge it. `factoryd config check` only warns about a stale copy.\n"
	pulls := w.pulls()
	if len(pulls) != 1 {
		t.Fatalf("%d pull requests, want one", len(pulls))
	}
	pr := pulls[0]
	if pr.User != "factory-agent" || pr.State != "open" || pr.Title != schemaTitle || pr.Body != body ||
		pr.Pull.Head != schemaBranch || pr.Pull.HeadRepo != schemaFork || pr.Pull.Base != "main" || len(pr.Comments) != 0 {
		t.Fatalf("pull request %+v (%+v), want #1 by the bot from its fork's %s, open, titled %q, with the body\n%s", pr, pr.Pull, schemaBranch, schemaTitle, body)
	}
	files, err := w.client.PullRequestFiles(t.Context(), "sf", "ai-software-factory-infra", 1)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range files {
		names = append(names, f.Filename)
	}
	slices.Sort(names)
	if !slices.Equal(names, wantFiles) {
		t.Fatalf("the pull request's files %v, want %v", names, wantFiles)
	}
	if got := w.writes(); !slices.Contains(got, "POST "+schemaAPI+schemaUp+"/forks basic factory-agent") ||
		schemaCount(got, "POST "+schemaAPI+schemaUp+"/pulls basic factory-agent") != 1 {
		t.Fatalf("writes %q, want the fork made and one pull request opened, both as the bot", got)
	}

	// the second boot finds its pull request open and writes nothing new
	before := len(w.writes())
	w.sync(t)
	if len(w.pulls()) != 1 || slices.ContainsFunc(w.writes()[before:], func(l string) bool { return !strings.Contains(l, "/merge") }) {
		t.Fatalf("second boot: %d pull requests, writes %q; want the one, and no write but a merge try", len(w.pulls()), w.writes()[before:])
	}

	// a human closed it and main took the branch: the boot after cuts it afresh
	first := w.pulls()[0]
	w.forge.Edit(func() { first.State = "closed" })
	w.forge.Commit(schemaFork, schemaBranch, "as if main had taken it", map[string]string{"factory/schema/policy.schema.json": string(w.schemas["policy.schema.json"])})
	before = len(w.writes())
	w.sync(t)
	if got := w.pulls(); len(got) != 2 || got[0].State != "closed" || got[1].State != "open" || got[1].Number != 2 {
		t.Fatalf("after a close: %d pull requests, want the closed one and #2 open", len(got))
	}
	if got := w.writes()[before:]; !slices.Contains(got, "DELETE "+schemaAPI+schemaFork+"/branches/factory%2Fschema-0123456789ab basic factory-agent") &&
		!slices.Contains(got, "DELETE "+schemaAPI+schemaFork+"/branches/factory/schema-0123456789ab basic factory-agent") {
		t.Fatalf("writes %q, want the old branch deleted", got)
	}
	if got := w.changed(t, schemaBranch); !slices.Equal(got, wantFiles) {
		t.Fatalf("the cut afresh branch changes %v, want %v", got, wantFiles)
	}
}

// an older build's schema pull request is closed once the new one stands,
// with a comment naming it; a person's pull request stays open
func TestASchemaPassClosesAnOlderBuildsPullRequestAndLeavesAPersons(t *testing.T) {
	w := newSchemaWorld(t, func(main map[string]string) { main["factory/schema/policy.schema.json"] = "{}\n" })
	w.olderBuildPull(t)
	w.forge.Commit(schemaUp, "factory/schema-mine", "by hand", map[string]string{"x": "1\n"})
	w.forge.AddPull(schemaUp, "", "factory/schema-mine", "main", "sebastian", "Schema copies by hand")
	w.sync(t)
	w.sync(t)

	pulls := w.pulls()
	if len(pulls) != 3 || pulls[0].State != "closed" || pulls[1].State != "open" || pulls[2].Title != schemaTitle || pulls[2].State != "open" {
		t.Fatalf("pull requests %+v, want #1 closed, #2 open, #3 the new one open", pulls)
	}
	var comments []string
	for _, p := range pulls {
		for _, c := range p.Comments {
			comments = append(comments, "#"+strconv.FormatInt(p.Number, 10)+" by "+c.User+": "+c.Body)
		}
	}
	if want := []string{"#1 by factory-agent: Closed by the factory: #3 replaces it."}; !slices.Equal(comments, want) {
		t.Errorf("comments %q, want %q", comments, want)
	}
	var patches []string
	for _, c := range w.forge.Calls(http.MethodPatch) {
		if strings.Contains(c, "/pulls/") {
			patches = append(patches, c)
		}
	}
	if want := []string{"PATCH " + schemaAPI + schemaUp + "/pulls/1 basic factory-agent"}; !slices.Equal(patches, want) {
		t.Errorf("patches %q, want %q: the person's pull request is left", patches, want)
	}
}

// equal copies open nothing and close the bot's open schema pull request
func TestASchemaPassOnEqualCopiesClosesTheBotsPullRequestAndMakesNoFork(t *testing.T) {
	w := newSchemaWorld(t, nil)
	w.olderBuildPull(t)
	w.forge.Reset()
	w.sync(t)

	pulls := w.pulls()
	if len(pulls) != 1 || pulls[0].State != "closed" {
		t.Fatalf("pull requests %+v; want #1 closed", pulls)
	}
	want := "Closed by the factory: the copies on main equal the factory's schemas of build 0123456."
	if len(pulls[0].Comments) != 1 || pulls[0].Comments[0].User != "factory-agent" || pulls[0].Comments[0].Body != want {
		t.Errorf("comments %+v, want the bot's %q", pulls[0].Comments, want)
	}
	if got, want := w.writes(), []string{
		"PATCH " + schemaAPI + schemaUp + "/pulls/1 basic factory-agent",
		"POST " + schemaAPI + schemaUp + "/issues/1/comments basic factory-agent",
	}; !slices.Equal(got, want) {
		t.Errorf("writes %q, want %q", got, want)
	}
}

// a credential without access to sf's repository, as the projects token
// has none, files nothing
func TestASchemaPassWithACredentialWithoutAccessFilesNothing(t *testing.T) {
	w := newSchemaWorld(t, func(main map[string]string) { main["factory/schema/policy.schema.json"] = "{}\n" })
	w.copier.Forgejo = w.client.As(projectsUser, projectsToken)
	if err := w.copier.SyncOnce(t.Context(), 1, 0); err == nil {
		t.Fatal("the projects token filed the schema copies")
	}
	if got := w.pulls(); len(got) != 0 {
		t.Fatalf("pull requests %+v, want none", got)
	}
}

// copies an older build wrote, holding a key this build removed: the pass
// writes them over with this build's schemas and commit
func TestASchemaPassWritesOverAnOlderBuildsCopy(t *testing.T) {
	w := newSchemaWorld(t, nil)
	w.forge.Commit(schemaUp, "main", "an older build's copies", map[string]string{
		"factory/schema/policy.schema.json": w.reworded(t, true),
		"factory/schema/commit":             stampCommit(w.older),
	})
	w.main["factory/schema/policy.schema.json"], w.main["factory/schema/commit"] = w.reworded(t, true), stampCommit(w.older)
	w.sync(t)

	if got, want := w.changed(t, schemaBranch), []string{"factory/schema/commit", "factory/schema/policy.schema.json"}; !slices.Equal(got, want) {
		t.Fatalf("the branch changes %v, want %v", got, want)
	}
	if got, _ := w.forge.File(schemaFork, schemaBranch, "factory/schema/policy.schema.json"); got != string(w.schemas["policy.schema.json"]) {
		t.Fatalf("the branch holds %.40q for the policy schema", got)
	}
	if got, _ := w.forge.File(schemaFork, schemaBranch, "factory/schema/commit"); got != stampCommit(w.mine) {
		t.Fatalf("the branch holds the commit %q", got)
	}
	if pulls := w.pulls(); len(pulls) != 1 || pulls[0].State != "open" {
		t.Fatalf("pull requests %+v, want one open", pulls)
	}
}

// copies written before the copies named their commit: every build that
// names one is newer, so the pass writes them over, a removed key and all
func TestASchemaPassWritesOverCopiesThatNameNoCommit(t *testing.T) {
	w := newSchemaWorld(t, nil)
	w.forge.Commit(schemaUp, "main", "copies before the commit file", map[string]string{"factory/schema/policy.schema.json": w.reworded(t, true)})
	w.main["factory/schema/policy.schema.json"] = w.reworded(t, true)
	w.sync(t)
	if got, want := w.changed(t, schemaBranch), []string{"factory/schema/commit", "factory/schema/policy.schema.json"}; !slices.Equal(got, want) {
		t.Fatalf("the branch changes %v, want %v", got, want)
	}
}

// copies a newer build wrote, and copies from a commit off this build's line: the pass opens
// nothing, closes nothing, not even an older build's pull request, and writes nothing
func TestASchemaPassLeavesCopiesItsCommitDoesNotHold(t *testing.T) {
	for _, tc := range []struct {
		name   string
		commit func(w *schemaWorld) string
	}{
		{"a newer build", func(w *schemaWorld) string { return w.newer }},
		{"off the line", func(w *schemaWorld) string { return w.aside }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newSchemaWorld(t, nil)
			w.forge.Commit(schemaUp, "main", "another line's copies", map[string]string{
				"factory/schema/policy.schema.json": w.reworded(t, false),
				"factory/schema/commit":             stampCommit(tc.commit(w)),
			})
			w.olderBuildPull(t)
			w.forge.Reset()
			w.sync(t)
			pulls := w.pulls()
			if len(pulls) != 1 || pulls[0].State != "open" || len(pulls[0].Comments) != 0 || len(w.writes()) != 0 {
				t.Fatalf("pull requests %+v, writes %q; want the one open, no write", pulls, w.writes())
			}
		})
	}
}

// the lists are copies too: a stale one at the root and a missing one go
// into the pull request beside the schemas, whole, and nothing else does
func TestASchemaPassWritesTheUpstreamLists(t *testing.T) {
	w := newSchemaWorld(t, func(main map[string]string) {
		main["upstream-images.txt"] = "old\n"
		delete(main, "upstream-files.txt")
	})
	w.sync(t)
	if got, want := w.changed(t, schemaBranch), []string{"factory/schema/commit", "upstream-files.txt", "upstream-images.txt"}; !slices.Equal(got, want) {
		t.Fatalf("the branch changes %v, want %v", got, want)
	}
	for name, b := range pins.ListFiles() {
		if got, _ := w.forge.File(schemaFork, schemaBranch, name); got != string(b) {
			t.Errorf("%s is not written whole", name)
		}
	}
	pulls := w.pulls()
	for _, line := range []string{"- `upstream-files.txt`: missing\n", "- `upstream-images.txt`: differs\n"} {
		if len(pulls) != 1 || !strings.Contains(pulls[0].Body, line) {
			t.Errorf("pull requests %+v lack %q", pulls, line)
		}
	}
}

// A cold Forgejo may refuse the first read: the pass is tried again, wait
// apart, and ends at the first that holds; every try that fails is the
// pass's error once the tries are used up, and a cancelled context ends the
// wait.
func TestASchemaPassIsTriedAgainWhileTheFirstReadsFail(t *testing.T) {
	headPath := "GET " + schemaAPI + schemaUp + "/branches/main"
	t.Run("a later try holds", func(t *testing.T) {
		w := newSchemaWorld(t, func(main map[string]string) { main["factory/schema/policy.schema.json"] = "{}\n" })
		head, tries := w.forge.Branch(schemaUp, "main"), 0
		w.forge.Handle(headPath, func(rw http.ResponseWriter, _ *http.Request) {
			tries++
			if tries < 3 {
				http.Error(rw, `{"message":"cold"}`, http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(rw).Encode(map[string]any{"commit": map[string]string{"id": head}})
		})
		if err := w.copier.SyncOnce(t.Context(), 5, 0); err != nil {
			t.Fatal(err)
		}
		if tries != 3 || len(w.pulls()) != 1 {
			t.Fatalf("head read %d times, %d pull requests; want 3 and one", tries, len(w.pulls()))
		}
	})
	t.Run("every try fails", func(t *testing.T) {
		w := newSchemaWorld(t, nil)
		w.forge.Fail(headPath, http.StatusNotFound, `{"message":"gone"}`)
		if err := w.copier.SyncOnce(t.Context(), 3, 0); err == nil {
			t.Fatal("the pass succeeded on a Forgejo that never answered")
		}
		reads := 0
		for _, r := range w.forge.Requests() {
			if r.Method == http.MethodGet && r.Path == schemaAPI+schemaUp+"/branches/main" {
				reads++
			}
		}
		if reads != 3 {
			t.Fatalf("head read %d times, want one per try", reads)
		}
	})
	t.Run("the context ends the wait", func(t *testing.T) {
		w := newSchemaWorld(t, nil)
		ctx, cancel := context.WithCancel(t.Context())
		w.forge.Handle(headPath, func(rw http.ResponseWriter, _ *http.Request) {
			cancel()
			http.Error(rw, `{"message":"cold"}`, http.StatusServiceUnavailable)
		})
		err := w.copier.SyncOnce(ctx, 5, 1<<62)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("SyncOnce = %v, want the context's end", err)
		}
	})
}
