package console

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// routeParity is the routes' parity rule: each GET route names a tool the
// agent is offered or an exception's reason, never both or neither.
func routeParity(c *Console, routes []getRoute) error {
	var errs []error
	for _, rt := range routes {
		_, offered := c.chatTool(rt.tool)
		switch {
		case rt.tool == "" && rt.none == "":
			errs = append(errs, fmt.Errorf("%s names neither a tool nor an exception", rt.pattern))
		case rt.tool != "" && rt.none != "":
			errs = append(errs, fmt.Errorf("%s names tool %s and an exception", rt.pattern, rt.tool))
		case rt.tool != "" && !offered:
			errs = append(errs, fmt.Errorf("%s names tool %s, which the agent is not offered", rt.pattern, rt.tool))
		}
	}
	return errors.Join(errs...)
}

// handBuilt is a route registered outside getRoutes and postRoutes.
var handBuilt = regexp.MustCompile(`mux\.Handle(Func)?\("(GET |POST )?/`)

// Every GET route comes from getRoutes and names a tool or an exception. Each tool answers
// alice, who writes the factory's code, and bob, who writes only demo, as its page does: the
// page shows and the tool reads, or the tool refuses in the page's words.
func TestEveryConsolePageIsAChatTool(t *testing.T) {
	r := newRig(t)
	members(r)
	routes, err := r.c.getRoutes()
	if err != nil {
		t.Fatal(err)
	}
	if err := routeParity(r.c, routes); err != nil {
		t.Fatal(err)
	}
	if err := r.c.checkAccess(); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if m := handBuilt.Find(b); m != nil && !strings.HasSuffix(f, "_test.go") {
			t.Errorf("%s registers %s by hand: a GET route belongs in getRoutes", f, m)
		}
	}
	args := map[string]toolInput{"costs": {By: "day"}}
	for _, m := range []struct{ user, project string }{{"alice", "ai-software-factory-code"}, {"bob", "demo"}} {
		ck, s := memberLogin(t, r, m.user)
		p, _, err := r.c.projectOf(context.Background(), m.project)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, s))
		trn := &turn{c: r.c, r: req, a: actor{s: s, repository: p.Repository, via: kernel.ViaChat}, p: p}
		for _, rt := range routes {
			if rt.tool == "" {
				continue
			}
			rec := r.do(httptest.NewRequest(http.MethodGet, strings.ReplaceAll(strings.TrimPrefix(rt.pattern, "GET "), "{$}", ""), nil), ck)
			tool, _ := r.c.chatTool(rt.tool)
			err := trn.admitTool(tool.name, args[rt.tool])
			if err == nil {
				_, _, err = trn.runWrite(tool, args[rt.tool])
			}
			var no *refusal
			switch page := strings.TrimSpace(rec.Body.String()); {
			case rec.Code == http.StatusOK && err != nil:
				t.Errorf("%s shows %s the page, and %s refuses: %v", rt.pattern, m.user, rt.tool, err)
			case rec.Code != http.StatusOK && (!errors.As(err, &no) || no.status != rec.Code || no.msg != page):
				t.Errorf("%s answers %s %d %q, and %s %v", rt.pattern, m.user, rec.Code, page, rt.tool, err)
			}
		}
	}
}

// pageFixture gives r four alerts (three judged, two the same cause as
// another card, #11 and t-n, a card without an issue), two commissions (a server
// with its firewall, a standing volume), two projects (one exported), a
// policy with two projects' caps and five ledger rows: t-m's small
// 0.5 and search 0.1 on 2026-10-10, t-r's big 1.2 and
// review/big 0.3 and t-m's search 0.2 on 2026-10-11.
func pageFixture(r *rig) {
	r.alerts.rows = []factoryd.Alert{
		{ID: 7, Kind: "escalation", Source: "cap", TaskID: "t-r", RaisedAt: time.Date(2026, 10, 11, 9, 30, 0, 0, time.UTC)},
		{ID: 6, Kind: factoryd.AlertSupervisorTrip, Source: "detector", TaskID: "t-m", RaisedAt: time.Date(2026, 10, 10, 8, 0, 0, 0, time.UTC),
			Verdict: factoryd.VerdictNoise, ResolvedBy: "sebastian"},
		{ID: 5, Kind: "escalation", Source: "agent", TaskID: "t-e", RaisedAt: time.Date(2026, 10, 9, 7, 0, 0, 0, time.UTC),
			Verdict: factoryd.VerdictSameCause, ResolvedBy: "sebastian", Detail: map[string]any{"same_as": "t-r"}},
		{ID: 4, Kind: "escalation", Source: "agent", TaskID: "t-m", RaisedAt: time.Date(2026, 10, 8, 6, 0, 0, 0, time.UTC),
			Verdict: factoryd.VerdictSameCause, ResolvedBy: "sebastian", Detail: map[string]any{"same_as": "t-n"}},
	}
	r.tasks.mu.Lock()
	r.tasks.tasks = append(r.tasks.tasks, factoryd.BoardTask{Task: kernel.Task{ID: "t-n", Kind: "agent", Status: "queued",
		Track: policy.TrackDirect, Repository: "sf/code", Objective: "Tidy the docs."}})
	r.tasks.mu.Unlock()
	r.resources.rows = []cloudres.Resource{
		{ID: 14, Kind: cloudres.KindFirewall, Repo: "sf/code", OwnerRef: "t-res", State: cloudres.StateLive, HoldID: 7,
			Lifetime: cloudres.LifetimeLease, LeaseExpires: time.Now().Add(time.Hour)},
		{ID: 11, Kind: cloudres.KindServer, Size: "cx23", Repo: "sf/code", OwnerRef: "t-res", State: cloudres.StateLive, HoldID: 7,
			Lifetime: cloudres.LifetimeLease, MonthlyEUR: 4.1616, LeaseExpires: time.Now().Add(time.Hour)},
		{ID: 12, Kind: cloudres.KindVolume, Repo: "demo-app/demo-app", OwnerRef: "t-vol", State: cloudres.StateLive, HoldID: 8,
			Lifetime: cloudres.LifetimeStanding, MonthlyEUR: 1},
	}
	r.projects.rows = []kernel.Project{projectRows()[0], {Name: "ready-app", Repository: "ready/app", MergeRule: "auto",
		Objects: policy.ObjectsFactory, Agents: "coder", File: true, GitToken: "g", ReadyAt: time.Date(2026, 10, 11, 9, 30, 0, 0, time.UTC)}}
	r.mirrors.rows["ready-app "+factoryd.MirrorExport] = factoryd.Mirror{Project: "ready-app", Direction: factoryd.MirrorExport,
		Remote: "acme/ready", Mode: factoryd.ModeMirror, State: "mirrored"}
	r.ledger.monthCaps = map[string]float64{"demo-app": 25, "infra": 10}
	r.ledger.files = map[string]policy.ProjectConfig{"linkshort": {Repository: "linkshort/linkshort", Approvers: []string{"alice"}}}
	r.ledger.risk = policy.Risk{Default: "normal",
		Classes: []policy.RiskClass{{Name: "high", Outcome: policy.OutcomeRequiresApproval, Migration: true}, {Name: "normal", Outcome: policy.OutcomeAuto}},
		Rules:   []policy.RiskRule{{Paths: []string{"internal/factoryd/migrations/**", "deploy/**"}, Class: "high"}}}
	r.ledger.costs = policy.Costs{From: "2026-10-01", To: "2026-10-11",
		Days: []policy.DayCost{
			{Day: "2026-10-10", ByKind: map[string]float64{policy.KindModel: 0.5, policy.KindTool: 0.1}, Total: 0.6},
			{Day: "2026-10-11", ByKind: map[string]float64{policy.KindModel: 1.5, policy.KindTool: 0.2}, Total: 1.7},
		},
		Tasks: []policy.TaskCost{
			{TaskID: "t-r", EUR: 1.5, Lines: []policy.CostLine{{Kind: policy.KindModel, Ref: "big", EUR: 1.2},
				{Kind: policy.KindModel, Ref: "review/big", EUR: 0.3}}},
			{TaskID: "t-m", EUR: 0.8, Lines: []policy.CostLine{{Kind: policy.KindModel, Ref: "small", EUR: 0.5},
				{Kind: policy.KindTool, Ref: "search", EUR: 0.3}}},
		}}
}

// noPolicy is the rig's ledger with the policy unreadable.
type noPolicy struct{ *fakeLedger }

func (noPolicy) CurrentPolicy(context.Context) (policy.Version, bool, error) {
	return policy.Version{}, false, errors.New("pq: connection refused")
}

// Bob writes demo only: each factory button and, from demo's chat, each page write is refused
// in the words the factory's pages answer him with. Buttons refuse before any policy read,
// the chat at the proposal, and nothing is judged, promoted or released.
func TestPageWritesRefuseNonWriters(t *testing.T) {
	r, _, g := newChatRig(t)
	pageFixture(r)
	members(r)
	g.project = "demo"
	ck, s := memberLogin(t, r, "bob")
	words := "Only the writers of the factory's own code see the factory's pages."
	for _, policies := range []Policies{r.ledger, noPolicy{r.ledger}} {
		r.c.cfg.Policies = policies
		for _, path := range []string{"/resources/11/promote", "/resources/11/release"} {
			page := r.do(post(path, url.Values{"csrf": {s.csrf}, "verdict": {"noise"}}), ck)
			equal(t, path, []any{page.Code, strings.TrimSpace(page.Body.String())}, []any{http.StatusForbidden, words})
		}
	}
	r.c.cfg.Policies = r.ledger
	// bob's chat does not offer the tools, so he cannot fetch them, and a
	// call of one meets its own refusal
	for _, name := range []string{"promote_resource", "release_resource"} {
		args := `{"id":11}`
		g.replies = [][]string{{call(1, ToolSchemaName, `{"name":"`+name+`"}`, name, args)}, {say("Refused.")}}
		_, events, _ := chatPost(t, r, ck, s, "/projects/demo/chat", url.Values{"message": {"do it"}})
		equal(t, name+" by bob with no fetch", len(events), 4)
		_, _, fetch := toolEvent(t, events[0])
		if !strings.HasPrefix(fetch, "There is no rare tool "+name+". The rare tools are: ") {
			t.Errorf("bob's fetch of %s = %q, want no such rare tool", name, fetch)
		}
		_, _, run := toolEvent(t, events[1])
		equal(t, name+" by bob with no fetch", run, "Refused: "+words)
	}
	for _, confirm := range [][]string{nil, {}} {
		if confirm != nil {
			r.ledger.chat = &policy.ChatConfig{Confirm: confirm}
		}
		for _, c := range [][2]string{{"promote_resource", `{"id":11}`}, {"release_resource", `{"id":11}`}} {
			g.replies = [][]string{{call(1, c[0], c[1])}, {say("Refused.")}}
			_, events, _ := chatPost(t, r, ck, s, "/projects/demo/chat", url.Values{"message": {"do it"}})
			equal(t, c[0]+" by bob", events, []string{
				`tool {"arguments":` + c[1] + `,"duration_ms":0,"name":"` + c[0] + `","result":"Refused: ` + words + `"}`, `text {"text":"Refused."}`, `done {}`})
		}
	}
	equal(t, "the resource calls", r.resources.calls, []string(nil))
}

type healthStub struct{}

func (healthStub) DeploymentHealth(_ context.Context, ns, name string, _ time.Time) (kube.DeploymentHealth, error) {
	return kube.DeploymentHealth{Namespace: ns, Name: name, Desired: 1, Ready: 1, Updated: 1, Available: 1}, nil
}

func (healthStub) Deployments(context.Context, string) ([]kube.DeploymentState, error) {
	return nil, nil
}

// deployment_health reads in the turn's project's namespaces and refuses
// another project's, naming the project's own.
func TestDeploymentHealthIsScopedToTheTurnsProject(t *testing.T) {
	r, _, g := newChatRig(t)
	equal(t, "the reads", reads(t, r, g, "deployment_health", `{"deployment":"factoryd"}`, "deployment_health", `{"deployment":"forgejo","namespace":"forgejo"}`), []string{
		"Deployment factoryd in namespace factory: 1 of 1 ready (1 updated, 1 available)\nReplicaSets: none\nPods: none\nEvents of the last hour: none",
		"Refused: namespace forgejo is none of project ai-software-factory-code's namespaces (factory): name one or leave namespace out",
	})
}

// The window form reads the whole platform's incident log: a human
// without the factory's access reads a session of their project's card,
// and the window is refused with that way to ask.
func TestChatClusterFactsWindowNeedsTheFactorysAccess(t *testing.T) {
	r, _, g := newChatRig(t)
	members(r)
	r.ledger.files = map[string]policy.ProjectConfig{"demo": {Repository: "demo/demo", MergeRule: "human", Objects: "factory",
		Agents: "coder", Process: "maintenance"}}
	r.tasks.set("", kernel.Task{ID: "t-dm", Kind: "agent", Status: "running", Track: policy.TrackDirect, Process: "maintenance",
		Repository: "demo/demo", IssueNumber: 3, Objective: "Fix the login."})
	r.objects["sessions/t-dm/timeline.jsonl"] = []byte(readsTimeline)
	r.deaths = map[[2]string]kube.DeathRecord{{"t-dm", "s-1"}: {Class: kube.DeathPlatform, Rule: kube.RuleGuardKill,
		At: time.Date(2026, 10, 11, 9, 40, 0, 0, time.UTC), Node: "n1", KillSource: "guard"}}
	g.project = "demo"
	ck, s := memberLogin(t, r, "bob")
	g.replies = [][]string{{fetchCall(1, "cluster_facts", `{"task_id":"t-dm","n":1}`,
		"cluster_facts", `{"since":"2026-10-22T09:00:00Z","until":"2026-10-22T10:00:00Z"}`)}, {say("ok")}}
	chatPost(t, r, ck, s, "/projects/demo/chat", url.Values{"message": {"what did the cluster do?"}})
	calls := g.calls()
	msgs := messages(t, calls[len(calls)-1])
	var got []string
	for _, m := range msgs[len(msgs)-2:] {
		got = append(got, m["content"].(string))
	}
	equal(t, "the reads", got, []string{
		"class: platform\nrule: guard_kill\nat: 2026-10-11T09:40:00Z\nnode: n1\nkill: memory guard",
		"Refused: Only the writers of the factory's own code read the platform's incident log: ask about a session of one of this project's cards instead.",
	})
}

func TestChatClusterFactsRefusesAnotherProjectsCard(t *testing.T) {
	r, _, g := newChatRig(t)
	r.tasks.tasks = append(r.tasks.tasks, factoryd.BoardTask{Task: kernel.Task{ID: "t-ls", Kind: "agent", Status: "queued", Repository: "sf/other", IssueNumber: 5}})
	equal(t, "the reads", reads(t, r, g, "cluster_facts", `{"task_id":"t-ls"}`), []string{"Refused: There is no card t-ls in this project."})
}
