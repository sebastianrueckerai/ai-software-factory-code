package console

import (
	"context"
	"encoding/base64"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// noDraws is the pool's words of a project with no draws this month under
// the default pool.
const noDraws = "0 of 30 sessions, 0 h of 30 h agent time and 0.00 of 60.00 EUR drawn this UTC month"

// defaultPoolRead is the settings and policy reads' pool line over the
// fixtures' loaded policy for a project with no draws: the identity and
// this UTC month with the default pool's three parts.
func defaultPoolRead() string {
	return "Pool (policy version 4 (commit c9d98bb), " + time.Now().UTC().Format("2006-01") + " UTC): " + noDraws
}

// poolRig is a rig whose project ai-software-factory-code sets pool as its
// escalation block's pool (nil for none) and whose cards drew drawn this
// month, or a draw read that fails with fail.
func poolRig(t *testing.T, pool *policy.Draw, drawn policy.Draw, fail error) *rig {
	t.Helper()
	r := newRig(t)
	pc := policy.ProjectConfig{Repository: "sf/code", MergeRule: "human", Objects: "factory", Agents: "coder", Process: "maintenance"}
	if pool != nil {
		pc.Escalation = &policy.Escalation{Pool: *pool}
	}
	r.ledger.files = map[string]policy.ProjectConfig{"ai-software-factory-code": pc}
	r.drawn, r.drawnErr = drawn, fail
	return r
}

// poolFace is the project's face as every reader reads it: the status
// line's pool, the board's text and HTML, and the chat's status line,
// one projection through them all.
func poolFace(t *testing.T, r *rig) (pool poolLine, board, html, snap string) {
	t.Helper()
	ck, s := r.loggedIn(t)
	req := httptest.NewRequest(http.MethodGet, "/board?project=ai-software-factory-code", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, s))
	d, err := r.c.boardOf(req, boardFilter{Project: "ai-software-factory-code"}, actor{})
	if err != nil {
		t.Fatalf("the board of ai-software-factory-code: %v", err)
	}
	rec := r.do(httptest.NewRequest(http.MethodGet, "/board?project=ai-software-factory-code", nil), ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /board = %d: %s", rec.Code, rec.Body)
	}
	snap, err = (&turn{c: r.c, r: req, a: actor{s: s, repository: "sf/code", via: kernel.ViaChat, decider: "agent"},
		p: kernel.Project{Name: "ai-software-factory-code", Repository: "sf/code"}}).snapshot()
	if err != nil {
		t.Fatalf("the project's status line: %v", err)
	}
	// the template's escaping alone differs; the figures are the same words
	return d.Status.Pool, boardWords(d), strings.ReplaceAll(rec.Body.String(), "&#39;", "'"), snap
}

// The project face's pool is one projection that the board's HTML and text and the chat's status
// line read. It draws the three parts against the pool the tree sets, falls back to the default
// where the file sets none, names each part past its pool, and never reads an unreadable draw as zero.
func TestProjectPoolStatus(t *testing.T) {
	for _, tc := range []struct {
		name              string
		pool              *policy.Draw
		drawn             policy.Draw
		fail              error
		present, readable bool
		overdrawn         bool
		want              string
	}{
		{name: "the default", drawn: policy.Draw{Sessions: 3, AgentTime: 90 * time.Minute, EUR: 4.5}, readable: true,
			want: "3 of 30 sessions, 1 h 30 min of 30 h agent time and 4.50 of 60.00 EUR drawn this UTC month"},
		{name: "its own money", pool: &policy.Draw{EUR: 10}, drawn: policy.Draw{EUR: 3}, present: true, readable: true,
			want: "0 of 30 sessions, 0 h of 30 h agent time and 3.00 of 10.00 EUR drawn this UTC month"},
		{name: "overdrawn", pool: &policy.Draw{Sessions: 2, AgentTime: time.Hour, EUR: 2}, drawn: policy.Draw{Sessions: 3, AgentTime: 61 * time.Minute, EUR: 2},
			present: true, readable: true, overdrawn: true,
			want: "3 of 2 sessions, 1 h 1 min of 1 h agent time and 2.00 of 2.00 EUR drawn this UTC month, overdrawn in sessions and agent time: only the human draws more of those parts until the month turns"},
		{name: "unreadable draws", pool: &policy.Draw{EUR: 10}, fail: errors.New("the store is down"), present: true,
			want: "the pool is 30 sessions, 30 h of agent time and 10.00 EUR this UTC month, but what its cards drew could not be read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, board, html, snap := poolFace(t, poolRig(t, tc.pool, tc.drawn, tc.fail))
			if pool.Present != tc.present || pool.Readable != tc.readable || pool.Overdrawn != tc.overdrawn || pool.Words != tc.want {
				t.Errorf("the pool = present %v, readable %v, overdrawn %v, %q; want %v, %v, %v, %q",
					pool.Present, pool.Readable, pool.Overdrawn, pool.Words, tc.present, tc.readable, tc.overdrawn, tc.want)
			}
			if len(pool.Month) != 7 || !strings.Contains(pool.Policy, "policy version") {
				t.Errorf("the pool's month %q or policy identity %q is blank", pool.Month, pool.Policy)
			}
			for name, got := range map[string]string{"the board's text": board, "the board's HTML": html, "the chat's status line": snap} {
				if !strings.Contains(got, tc.want) {
					t.Errorf("%s lacks the pool's words %q:\n%s", name, tc.want, got)
				}
			}
		})
	}
}

// poolTool runs the settings or policy page read as the rig's member and
// answers what the agent reads.
func poolTool(t *testing.T, r *rig, name string) string {
	t.Helper()
	_, s := r.loggedIn(t)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, s))
	tool, _ := r.c.chatTool(name)
	out, _, err := runWriteOn(tool, &turn{c: r.c, r: req, a: actor{s: s, repository: "sf/code", via: kernel.ViaChat},
		p: kernel.Project{Name: "ai-software-factory-code", Repository: "sf/code"}}, toolInput{})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return out
}

// The settings and policy read-outs carry the project face's pool identically in the HTML and
// in the chat reads, with the loaded policy's identity. An unreadable draw stays its own row.
func TestSettingsPolicyPool(t *testing.T) {
	r := poolRig(t, &policy.Draw{EUR: 10}, policy.Draw{Sessions: 3, EUR: 4}, nil)
	ck, _ := r.loggedIn(t)
	settings := r.do(httptest.NewRequest(http.MethodGet, "/settings?project=ai-software-factory-code", nil), ck).Body.String()
	policyPage := r.do(httptest.NewRequest(http.MethodGet, "/policy", nil), ck).Body.String()
	chatSettings, chatPolicy := poolTool(t, r, "settings"), poolTool(t, r, "policy")
	const figures = "3 of 30 sessions, 0 h of 30 h agent time and 4.00 of 10.00 EUR drawn this UTC month"
	id := func(page, name string) string {
		t.Helper()
		m := poolIdentity.FindStringSubmatch(page)
		if m == nil {
			t.Fatalf("%s carries no pool identity:\n%s", name, page)
		}
		return m[0]
	}
	identities := map[string]string{
		"the settings page": id(settings, "the settings page"),
		"the policy page":   id(policyPage, "the policy page"),
		"the settings read": id(chatSettings, "the settings read"),
		"the policy read":   id(chatPolicy, "the policy read"),
	}
	for name, want := range identities {
		for other, got := range identities {
			if want != got {
				t.Errorf("%s's loaded identity %q differs from %s's %q", name, want, other, got)
			}
		}
	}
	for name, page := range map[string]string{
		"the settings page": settings, "the policy page": policyPage,
		"the settings read": chatSettings, "the policy read": chatPolicy,
	} {
		if !strings.Contains(page, figures) {
			t.Errorf("%s lacks the pool's figures %q:\n%s", name, figures, page)
		}
		if !strings.Contains(page, "policy version 4 (commit c9d98bb)") {
			t.Errorf("%s lacks the loaded policy's identity:\n%s", name, page)
		}
	}
	if !strings.Contains(chatSettings, "Pool (policy version 4 (commit c9d98bb), ") {
		t.Errorf("the settings read lacks the pool's identity line:\n%s", chatSettings)
	}

	unreadable := poolRig(t, &policy.Draw{EUR: 10}, policy.Draw{}, errors.New("the store is down"))
	uck, _ := unreadable.loggedIn(t)
	rr := unreadable.do(httptest.NewRequest(http.MethodGet, "/settings?project=ai-software-factory-code", nil), uck).Body.String()
	if !strings.Contains(rr, "but what its cards drew could not be read") || strings.Contains(rr, "drawn this UTC month") {
		t.Errorf("the unreadable settings row reads as a draw:\n%s", rr)
	}
}

// poolIdentity matches the pool line's loaded-policy identity wherever a
// read-out shows it.
var poolIdentity = regexp.MustCompile(`policy version \d+ \(commit [0-9a-f]{7,}\)`)

// poolHead is demo-app's project file above the pool's money; poolFile
// is the file with its escalation pool of pool EUR.
const poolHead = "# demo\nrepository: demo-app/demo-app\nmerge_rule: human\nautonomy: assisted\nbudget:\n" +
	"  month_eur: 10\n  task_max_eur: 4\nescalation:\n  # the pool every rung draws from\n  pool:\n    sessions: 10\n"

func poolFile(pool string) string { return poolHead + "    eur: " + pool + "\n" }

// poolLoaded is demo-app's loaded project with an escalation pool of eur.
func poolLoaded(eur float64) policy.ProjectConfig {
	return policy.ProjectConfig{Repository: "demo-app/demo-app", Budget: &policy.ProjectBudget{MonthEUR: 10},
		Escalation: &policy.Escalation{Pool: policy.Draw{Sessions: 10, EUR: eur}}}
}

// poolWritesRig is the writes rig whose infra's main holds demo-app's
// file with an escalation pool of pool EUR, and whose check loads every
// candidate. The pool in force stays what fakeLedger's built-in holds
// until a test seats the policy of its own.
func poolWritesRig(t *testing.T, pool string) (*rig, *infraFake) {
	t.Helper()
	r, _ := newWritesRig(t)
	infra := withInfra(t, r)
	infra.files = map[string]string{"factory/projects/demo-app.yaml": poolFile(pool)}
	r.c.cfg.CheckChange = func(context.Context, map[string][]byte) ([]string, error) { return nil, nil }
	return r, infra
}

// The pool write on the writes rig replaces only escalation.pool.eur of the project file and
// keeps its comments and other lines. Each change is one commit, pull request, merge and reload
// with the check on the candidate, and every refusal (400, 409, 422) writes nothing.
func TestPoolPolicyWrite(t *testing.T) {
	r, infra := poolWritesRig(t, "10")
	next := 12.0
	reloads := 0
	r.c.cfg.PolicyReload = func(context.Context) error {
		reloads++
		r.ledger.files["demo-app"] = poolLoaded(next)
		return nil
	}
	var checked []string
	r.c.cfg.CheckChange = func(_ context.Context, changes map[string][]byte) ([]string, error) {
		for path, file := range changes {
			checked = append(checked, path+": "+string(file))
		}
		return nil, nil
	}
	_, s := r.loggedIn(t)
	a := actor{s: s, via: kernel.ViaChat}

	res, err := r.c.doSetPool(context.Background(), "demo-app", poolChange{action: poolSet, eur: 12,
		reason: "the load test needs a bigger pool", source: "blob1"}, a)
	if err != nil {
		t.Fatalf("doSetPool(set 12) = %v", err)
	}
	equal(t, "the set", res, poolResult{from: 10, confirmed: 12, to: 12, pr: 12, loaded: true})
	if len(infra.contents) != 1 || len(infra.pulls) != 1 || len(infra.merges) != 1 {
		t.Fatalf("the set wrote %d commits, %d pull requests, %d merges", len(infra.contents), len(infra.pulls), len(infra.merges))
	}
	body, branch := infra.contents[0].body, infra.contents[0].body["new_branch"].(string)
	change := body["files"].([]any)[0].(map[string]any)
	content, _ := base64.StdEncoding.DecodeString(change["content"].(string))
	landed := poolFile("12")
	if body["branch"] != "main" || !strings.HasPrefix(branch, "config-demo-app-") ||
		body["message"] != "Project demo-app: escalation pool 12.00 EUR\n\nFactory-Role: chat\nRequested-by: sebastian\n" ||
		change["operation"] != "update" || change["path"] != "factory/projects/demo-app.yaml" || change["sha"] != "blob1" || string(content) != landed {
		t.Fatalf("the commit = %+v (%q)", body, content)
	}
	if infra.pulls[0].body["head"] != branch || infra.pulls[0].body["base"] != "main" ||
		infra.pulls[0].body["title"] != "Project demo-app: escalation pool 12.00 EUR" {
		t.Fatalf("pulls = %+v", infra.pulls)
	}
	equal(t, "the reload", reloads, 1)
	equal(t, "the check", checked, []string{"projects/demo-app.yaml: " + landed})

	// The file changed since the proposal read it: the change refuses
	// with the blob the file now is, before any edit is judged, and
	// nothing is written.
	infra.mu.Lock()
	infra.files["factory/projects/demo-app.yaml"] = poolFile("8")
	infra.shas = map[string]string{"factory/projects/demo-app.yaml": "blob2"}
	infra.mu.Unlock()
	var no *refusal
	if _, err := r.c.doSetPool(context.Background(), "demo-app", poolChange{action: poolSet, eur: 12,
		reason: "proposed against the old file", source: "blob1"}, a); !errors.As(err, &no) ||
		no.status != http.StatusConflict || no.msg != "projects/demo-app.yaml changed since the change was proposed (its blob is now blob2): read it again and propose the change anew" {
		t.Fatalf("the stale source = %v", err)
	}
	equal(t, "writes after the refusal", []int{len(infra.contents), len(infra.pulls), len(infra.merges)}, []int{1, 1, 1})

	// A top-up corrected to the file as it now is grows the file's own
	// pool.
	res, err = r.c.doSetPool(context.Background(), "demo-app", poolChange{action: poolTopUp, eur: 4,
		reason: "corrected: the pool grows by the load test's need", source: "blob2"}, a)
	if err != nil {
		t.Fatalf("doSetPool(top up 4) = %v", err)
	}
	equal(t, "the top-up", res, poolResult{from: 8, confirmed: 4, to: 12, pr: 12, loaded: true})
	change = infra.contents[1].body["files"].([]any)[0].(map[string]any)
	content, _ = base64.StdEncoding.DecodeString(change["content"].(string))
	if infra.contents[1].body["message"] != "Project demo-app: escalation pool +4.00 EUR\n\nFactory-Role: chat\nRequested-by: sebastian\n" ||
		string(content) != poolFile("12") || change["sha"] != "blob2" {
		t.Fatalf("the top-up's commit = %+v (%q)", infra.contents[1].body, content)
	}
	equal(t, "two changes, two of each", []int{len(infra.contents), len(infra.pulls), len(infra.merges)}, []int{2, 2, 2})
	equal(t, "the reload after the top-up", reloads, 2)

	// A file with no escalation block gets one, with its pool and its
	// money, and nothing else moves.
	infra.mu.Lock()
	infra.files["factory/projects/demo-app.yaml"] = "# demo\nrepository: demo-app/demo-app\nmerge_rule: human\nautonomy: assisted\nbudget:\n  month_eur: 0\n"
	infra.shas["factory/projects/demo-app.yaml"] = "blob3"
	infra.mu.Unlock()
	next = 5
	res, err = r.c.doSetPool(context.Background(), "demo-app", poolChange{action: poolSet, eur: 5,
		reason: "the project sets its own pool", source: "blob3"}, a)
	if err != nil {
		t.Fatalf("doSetPool(set 5 onto no pool) = %v", err)
	}
	equal(t, "the first pool", res, poolResult{from: 0, confirmed: 5, to: 5, pr: 12, loaded: true})
	equal(t, "the file with its first pool", committed(t, infra, 2),
		"# demo\nrepository: demo-app/demo-app\nmerge_rule: human\nautonomy: assisted\nbudget:\n  month_eur: 0\nescalation:\n  pool:\n    eur: 5\n")

	// A two-place amount lands as its exact decimal, at a size a float's
	// own addition could not carry: the file holds the cents the member
	// confirmed, never a float's rendering.
	infra.mu.Lock()
	infra.files["factory/projects/demo-app.yaml"] = poolFile("0")
	infra.shas["factory/projects/demo-app.yaml"] = "blob4"
	infra.mu.Unlock()
	next = 123456789012.34
	res, err = r.c.doSetPool(context.Background(), "demo-app", poolChange{action: poolSet, eur: 123456789012.34,
		reason: "an exact two-place amount", source: "blob4"}, a)
	if err != nil {
		t.Fatalf("doSetPool(set 123456789012.34) = %v", err)
	}
	equal(t, "the exact set", res, poolResult{from: 0, confirmed: 123456789012.34, to: 123456789012.34, pr: 12, loaded: true})
	change = infra.contents[3].body["files"].([]any)[0].(map[string]any)
	content, _ = base64.StdEncoding.DecodeString(change["content"].(string))
	equal(t, "the file with its exact pool", string(content), poolFile("123456789012.34"))

	// An anchor nothing aliases changes nothing but its own value: the
	// pool lands with the anchor kept.
	anchored := "# demo\nrepository: demo-app/demo-app\nmerge_rule: human\nautonomy: assisted\nescalation:\n  pool:\n    eur: &eur 10\n"
	infra.mu.Lock()
	infra.files["factory/projects/demo-app.yaml"] = anchored
	infra.shas["factory/projects/demo-app.yaml"] = "blob5"
	infra.mu.Unlock()
	next = 6
	res, err = r.c.doSetPool(context.Background(), "demo-app", poolChange{action: poolSet, eur: 6,
		reason: "an anchored pool no alias shares", source: "blob5"}, a)
	if err != nil {
		t.Fatalf("doSetPool(set 6 onto an anchored pool) = %v", err)
	}
	equal(t, "the anchored set", res, poolResult{from: 10, confirmed: 6, to: 6, pr: 12, loaded: true})
	change = infra.contents[4].body["files"].([]any)[0].(map[string]any)
	content, _ = base64.StdEncoding.DecodeString(change["content"].(string))
	equal(t, "the file with its anchored pool", string(content), strings.Replace(anchored, "&eur 10", "&eur 6", 1))

	// The refusals write nothing: each seats the file the change meets
	// and answers its refusal before any commit, pull request, merge,
	// reload or row.
	why := poolChange{action: poolSet, eur: 5, reason: "why the pool moves", source: "blob1"}
	aliased := "projects/demo-app.yaml aliases its escalation block or its pool: a policy PR removes the YAML alias before a pool change"
	for _, row := range []struct {
		name    string
		project string
		file    string
		sha     string
		in      poolChange
		check   string
		status  int
		answer  string
	}{
		{"an unknown action", "demo-app", poolFile("10"), "blob1", poolChange{action: "double", eur: 5, reason: "why the pool moves", source: "blob1"}, "",
			400, "the pool's action is set or top_up"},
		{"a change without its reason", "demo-app", poolFile("10"), "blob1", poolChange{action: poolSet, eur: 5, source: "blob1"}, "",
			400, "a pool change names its reason"},
		{"a change without its source", "demo-app", poolFile("10"), "blob1", poolChange{action: poolSet, eur: 5, reason: "why the pool moves"}, "",
			400, "a pool change names the source of the project file it read"},
		{"a set of zero", "demo-app", poolFile("10"), "blob1", poolChange{action: poolSet, eur: 0, reason: "why the pool moves", source: "blob1"}, "",
			400, "a set takes an amount above 0 EUR: a pool of 0 takes the policy's figure"},
		{"a top-up of nothing", "demo-app", poolFile("10"), "blob1", poolChange{action: poolTopUp, eur: 0, reason: "why the pool moves", source: "blob1"}, "",
			400, "a top-up takes a positive amount in EUR"},
		{"an amount that is no number", "demo-app", poolFile("10"), "blob1", poolChange{action: poolSet, eur: math.Inf(1), reason: "why the pool moves", source: "blob1"}, "",
			400, "a pool change's amount is a finite number in EUR"},
		{"an amount too large", "demo-app", poolFile("10"), "blob1", poolChange{action: poolSet, eur: 1e18, reason: "why the pool moves", source: "blob1"}, "",
			400, "a pool change's amount is too large"},
		{"a project the policy does not hold", "elsewhere", poolFile("10"), "blob1", why, "",
			409, "the policy in force holds no project elsewhere"},
		{"a top-up of money the file does not set", "demo-app", "# demo\nrepository: demo-app/demo-app\nmerge_rule: human\nescalation:\n  pool:\n    sessions: 10\n", "blob1",
			poolChange{action: poolTopUp, eur: 5, reason: "why the pool moves", source: "blob1"}, "",
			409, "projects/demo-app.yaml sets no escalation.pool.eur, so the pool's money is the policy's: set the pool instead of a top-up"},
		{"an escalation block that is no mapping", "demo-app", "# demo\nrepository: demo-app/demo-app\nmerge_rule: human\nescalation: always\n", "blob1", why, "",
			409, "projects/demo-app.yaml holds an escalation block the pool cannot read: a policy PR corrects it"},
		{"a pool the file cannot hold", "demo-app", poolFile("1000000000000000000"), "blob1", why, "",
			409, "projects/demo-app.yaml holds an escalation.pool.eur the pool cannot take: a policy PR corrects it"},
		{"a stale source", "demo-app", poolFile("8"), "blob2", why, "",
			409, "projects/demo-app.yaml changed since the change was proposed (its blob is now blob2): read it again and propose the change anew"},
		{"a change of nothing", "demo-app", poolFile("5"), "blob1", poolChange{action: poolSet, eur: 5, reason: "why the pool moves", source: "blob1"}, "",
			409, "Nothing changes: projects/demo-app.yaml already holds this."},
		{"a sub-cent amount", "demo-app", poolFile("10"), "blob1", poolChange{action: poolSet, eur: 0.004, reason: "why the pool moves", source: "blob1"}, "",
			400, "a pool change's amount is whole cents"},
		{"a sub-cent top-up", "demo-app", poolFile("10"), "blob1", poolChange{action: poolTopUp, eur: 0.009, reason: "why the pool moves", source: "blob1"}, "",
			400, "a pool change's amount is whole cents"},
		{"an amount over the pool's bound", "demo-app", poolFile("10"), "blob1", poolChange{action: poolSet, eur: 900000000001, reason: "why the pool moves", source: "blob1"}, "",
			400, "a pool change's amount is too large"},
		{"a file pool over the bound", "demo-app", poolFile("2000000000000"), "blob1", why, "",
			409, "projects/demo-app.yaml holds an escalation.pool.eur the pool cannot take: a policy PR corrects it"},
		{"a file pool in sub-cents", "demo-app", poolFile("10.005"), "blob1", why, "",
			409, "projects/demo-app.yaml holds an escalation.pool.eur the pool cannot take: a policy PR corrects it"},
		{"an escalation block shared through a YAML alias", "demo-app", "# demo\nrepository: demo-app/demo-app\nmerge_rule: human\ndefaults: &d\n  pool:\n    eur: 10\nescalation: *d\n", "blob1", why, "",
			409, aliased},
		{"a pool shared through a YAML alias", "demo-app", "# demo\nrepository: demo-app/demo-app\nmerge_rule: human\nescalation:\n  pool: &p\n    eur: 10\n  card_draw: *p\n", "blob1", why, "",
			409, aliased},
		{"money shared through a YAML alias", "demo-app", "# demo\nrepository: demo-app/demo-app\nmerge_rule: human\nescalation:\n  pool:\n    eur: &eur 10\n  card_draw:\n    eur: *eur\n", "blob1", why, "",
			409, aliased},
		{"a top-up over the pool's bound", "demo-app", poolFile("899999999999.99"), "blob1",
			poolChange{action: poolTopUp, eur: 0.02, reason: "why the pool moves", source: "blob1"}, "",
			409, "a top-up over the pool of projects/demo-app.yaml does not fit: propose a set of the target instead"},
		{"a candidate the loader refuses", "demo-app", poolFile("10"), "blob1", why,
			"projects/demo-app.yaml: escalation: card_draw.eur 4 is above pool.eur 3",
			422, "The project file would not load: projects/demo-app.yaml: escalation: card_draw.eur 4 is above pool.eur 3"},
	} {
		t.Run(row.name, func(t *testing.T) {
			infra.mu.Lock()
			infra.files = map[string]string{"factory/projects/demo-app.yaml": row.file}
			infra.shas = map[string]string{"factory/projects/demo-app.yaml": row.sha}
			infra.contents, infra.pulls, infra.merges = nil, nil, nil
			infra.mu.Unlock()
			reloads, rows := 0, r.events.count()
			r.c.cfg.PolicyReload = func(context.Context) error { reloads++; return nil }
			r.c.cfg.CheckChange = func(context.Context, map[string][]byte) ([]string, error) {
				if row.check != "" {
					return []string{row.check}, nil
				}
				return nil, nil
			}
			var no *refusal
			if _, err := r.c.doSetPool(context.Background(), row.project, row.in, actor{s: s, via: kernel.ViaChat}); !errors.As(err, &no) ||
				no.status != row.status || no.msg != row.answer {
				t.Fatalf("doSetPool(%s) = %v, want %d %q", row.name, err, row.status, row.answer)
			}
			infra.mu.Lock()
			writes := len(infra.contents) + len(infra.pulls) + len(infra.merges)
			infra.mu.Unlock()
			if writes != 0 || reloads != 0 || r.events.count() != rows {
				t.Fatalf("%s wrote %d, reloaded %d and recorded %d rows", row.name, writes, reloads, r.events.count()-rows)
			}
		})
	}
}
