package console

import (
	"context"
	"fmt"
	"html/template"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// refsRig is the rig with sebastian's session in a context and a view
// whose board holds card #12, done.
func refsRig(t *testing.T) (*rig, context.Context, *boardView) {
	t.Helper()
	r := newRig(t)
	_, s := r.loggedIn(t)
	v := &boardView{byID: map[string]kernel.Task{
		"t-12": {ID: "t-12", Repository: "sf/code", IssueNumber: 12, Status: "done", Objective: "Add the login page"},
	}}
	return r, context.WithValue(t.Context(), ctxKey{}, s), v
}

// issueReads are the rig's Forgejo reads of issues and pull requests.
func issueReads(r *rig) []string {
	r.fg.mu.Lock()
	defer r.fg.mu.Unlock()
	var out []string
	for _, c := range r.fg.calls {
		if strings.HasPrefix(c, "GET /api/v1/repos/sf/code/issues/") {
			out = append(out, strings.Fields(c)[1])
		}
	}
	return out
}

// cardReads are the rig's TaskByIssue reads.
func cardReads(r *rig) []string {
	r.tasks.mu.Lock()
	defer r.tasks.mu.Unlock()
	return slices.Clone(r.tasks.byIssue)
}

// ref is the HTML of a reference to href, a card's drawer when tab is
// false, named by of.
func ref(n int, href string, tab bool, of string) string {
	t := ""
	if tab {
		t = ` target="_blank" rel="noopener"`
	}
	return fmt.Sprintf(`<a class="ref-link" href="%s"%s>#%d</a> <span class="ref-of">(%s)</span>`, href, t, n, of)
}

// Each reference names its target: a card opens its drawer, a pull request and an issue
// open in Forgejo, and each is followed by its title and state in words.
func TestLinkRefsNamesTheTarget(t *testing.T) {
	r, ctx, v := refsRig(t)
	r.tasks.tasks = append(r.tasks.tasks,
		factoryd.BoardTask{Task: kernel.Task{ID: "t-13", Repository: "sf/code", IssueNumber: 13, Status: "closed", Objective: "Fix the <script>alert(1)</script> & cache"}},
		factoryd.BoardTask{Task: kernel.Task{ID: "t-14", Repository: "sf/code", IssueNumber: 14, Status: "waiting-human", Objective: "Change two lines"}},
		factoryd.BoardTask{Task: kernel.Task{ID: "t-15", Repository: "sf/code", IssueNumber: 15, Status: "running", Track: policy.TrackPlan, Objective: "Plan the cache"}},
		factoryd.BoardTask{Task: kernel.Task{ID: "t-16", Repository: "sf/code", IssueNumber: 16, Status: "in-review", Objective: "Build the cache"}},
		factoryd.BoardTask{Task: kernel.Task{ID: "t-17", Repository: "sf/code", IssueNumber: 17, Status: "waiting-deps", Objective: "Wire the cache"}},
		factoryd.BoardTask{Task: kernel.Task{ID: "t-18", Repository: "sf/code", IssueNumber: 18, Status: "running"}})
	r.fg.issueReads = map[string]map[string]any{
		"/api/v1/repos/sf/code/issues/40": {"title": "Try the cache", "state": "closed", "pull_request": map[string]any{"merged": false}},
		"/api/v1/repos/sf/code/issues/41": {"title": "Land the cache", "state": "closed", "pull_request": map[string]any{"merged": true}},
		"/api/v1/repos/sf/code/issues/42": {"title": "Grow the cache", "state": "open", "pull_request": map[string]any{"merged": false}},
	}
	pulls := "https://git.example/sf/code/pulls/"
	for _, tt := range []struct{ text, want string }{
		{"Depends on #12", "Depends on " + ref(12, "#card=ai-software-factory-code/12", false, "Add the login page, done")},
		{"Continues #13.", "Continues " + ref(13, "#card=ai-software-factory-code/13", false, "Fix the &lt;script&gt;alert(1)&lt;/script&gt; &amp; cache, closed") + "."},
		{"#14, #15, #16 and #17", ref(14, "#card=ai-software-factory-code/14", false, "Change two lines, needs you") + ", " + ref(15, "#card=ai-software-factory-code/15", false, "Plan the cache, planning") + ", " +
			ref(16, "#card=ai-software-factory-code/16", false, "Build the cache, verifying") + " and " + ref(17, "#card=ai-software-factory-code/17", false, "Wire the cache, queued")},
		{"Carries #40.", "Carries " + ref(40, pulls+"40", true, "Try the cache, closed without a merge") + "."},
		{"#41 and #42", ref(41, pulls+"41", true, "Land the cache, merged") + " and " + ref(42, pulls+"42", true, "Grow the cache, open")},
		{"See #7", "See " + ref(7, "https://git.example/sf/code/issues/7", true, "Fix the cache, open")},
		{"After #18", "After " + ref(18, "#card=ai-software-factory-code/18", false, "building")},
		{"#950 is gone & so is <b>", `#950 is gone &amp; so is &lt;b&gt;`},
		{"Run `go test -run #12` and see:\n```\nfailed #12 & more\n```", "Run <code>go test -run #12</code> and see:\n<pre><code>\nfailed #12 &amp; more\n</code></pre>"},
		{"The x&#12 entity and a/#12 path", `The x&amp;#12 entity and a/#12 path`},
	} {
		equal(t, tt.text, r.c.linkRefs(ctx, v, "sf/code", tt.text), template.HTML(tt.want))
	}
}

// A number the board holds costs no read. One it does not is read once per render, however
// often a face names it.
func TestLinkRefsReadsOnlyWhatTheBoardLacks(t *testing.T) {
	r, ctx, v := refsRig(t)
	r.fg.issueReads = map[string]map[string]any{
		"/api/v1/repos/sf/code/issues/40": {"title": "Try the cache", "state": "open", "pull_request": map[string]any{"merged": false}},
	}
	for n := 100; n < 180; n++ {
		v.byID[fmt.Sprintf("t-%d", n)] = kernel.Task{ID: fmt.Sprintf("t-%d", n), Repository: "sf/code", IssueNumber: int64(n), Status: "queued", Objective: fmt.Sprintf("Card %d", n)}
	}
	for n := 100; n < 180; n++ {
		got := string(r.c.linkRefs(ctx, v, "sf/code", fmt.Sprintf("Waits for #%d and #40.", n-1)))
		if n > 100 && !strings.Contains(got, fmt.Sprintf(`#%d</a> <span class="ref-of">(Card %d, queued)</span>`, n-1, n-1)) {
			t.Fatalf("card %d reads %q", n, got)
		}
	}
	equal(t, "the store's reads of a render of 80 cards", cardReads(r), []string{"sf/code#99", "sf/code#40"})
	equal(t, "Forgejo's reads of a render of 80 cards", issueReads(r), []string{"/api/v1/repos/sf/code/issues/99", "/api/v1/repos/sf/code/issues/40"})
}

// A live card answers its number before a final one of the same issue,
// as the store's TaskByIssue does.
func TestLinkRefsTakesTheLiveCard(t *testing.T) {
	r, ctx, v := refsRig(t)
	v.byID["t-12b"] = kernel.Task{ID: "t-12b", Repository: "sf/code", IssueNumber: 12, Status: "queued", Objective: "Add the login page again"}
	v.byID["t-other"] = kernel.Task{ID: "t-other", Repository: "sf/other", IssueNumber: 12, Status: "running", Objective: "Another project's card"}
	equal(t, "#12", r.c.linkRefs(ctx, v, "sf/code", "#12"), template.HTML(ref(12, "#card=ai-software-factory-code/12", false, "Add the login page again, queued")))
}

// A link to a document of the project opens it in the drawer at its
// heading, a link to the web opens a tab, and any other target keeps its
// words.
func TestLinkRefsOpensDocumentsInTheDrawer(t *testing.T) {
	r, ctx, v := refsRig(t)
	r.ledger.chat = &policy.ChatConfig{DocRepo: "sf/docs"}
	withDocs(t, r, map[string]string{"docs/plans/cache.md": "# The cache plan\n\n## Phase B\n", "docs/roadmap.md": "# Roadmap\n"})
	text := "See [phase B](plans/cache.md#phase-b), [the roadmap](/docs/roadmap.md), [the site](https://example.com/a?b=1&c=2), " +
		"[a gone plan](plans/gone.md), [the code](../cmd/main.go) and [a script](javascript:steal)."
	want := `See <a class="doc-link" data-doc="docs/plans/cache.md" href="?doc=docs/plans/cache.md#phase-b">phase B</a>, ` +
		`<a class="doc-link" data-doc="docs/roadmap.md" href="?doc=docs/roadmap.md">the roadmap</a>, ` +
		`<a href="https://example.com/a?b=1&amp;c=2" target="_blank" rel="noopener">the site</a>, ` +
		`a gone plan, the code and a script.`
	equal(t, "the links", r.c.linkRefs(ctx, v, "sf/code", text), template.HTML(want))
}

// A CI run and a commit named in words link to their pages on the forge,
// in the card's repository; a run or a hash without its word stays text.
func TestLinkRefsLinksRunsAndCommits(t *testing.T) {
	r, ctx, v := refsRig(t)
	equal(t, "a run and a commit", r.c.linkRefs(ctx, v, "sf/code", "CI run 3384 on main failed at commit 3c9a1e0 after #12 merged."),
		template.HTML(`<a class="ref-link" href="https://git.example/sf/code/actions/runs/3384" target="_blank" rel="noopener">CI run 3384</a> on main failed at `+
			`<a class="ref-link" href="https://git.example/sf/code/commit/3c9a1e0" target="_blank" rel="noopener">commit 3c9a1e0</a> after `+
			ref(12, "#card=ai-software-factory-code/12", false, "Add the login page, done")+" merged."))
	equal(t, "no word, no link", r.c.linkRefs(ctx, v, "sf/code", "run 3384 failed at 3c9a1e0, and the commit message is short."),
		template.HTML("run 3384 failed at 3c9a1e0, and the commit message is short."))
	equal(t, "a word of the letters a to f beside a hash", r.c.linkRefs(ctx, v, "sf/code", "The commit defaced the page, and commit deface1 mends it."),
		template.HTML(`The commit defaced the page, and `+
			`<a class="ref-link" href="https://git.example/sf/code/commit/deface1" target="_blank" rel="noopener">commit deface1</a> mends it.`))
}
