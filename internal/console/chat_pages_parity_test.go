package console

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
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

// Each page read over the fixture, as the agent reads it in a turn with no OK and no event
// row: alerts, resources with the commission's actions, projects, the policy's limits, caps,
// risk classes and approvers, and the month's ledger.
func TestPageReadToolsOverFixtures(t *testing.T) {
	r, _, g := newChatRig(t)
	pageFixture(r)
	resources := "demo-app/demo-app:\n  12 volume live 1.00 EUR a month, releasable\n" +
		"sf/code:\n  14 firewall live 0.00 EUR a month\n  11 server live 4.16 EUR a month, promotable, releasable"
	equal(t, "the reads", reads(t, r, g, "alerts", `{}`, "alerts", `{"state":"all"}`, "resources", `{}`, "settings", `{}`, "policy", `{}`,
		"costs", `{"by":"day"}`, "costs", `{"by":"card"}`, "costs", `{"by":"tier"}`), []string{
		"Open alerts:\n7 escalation cap \"t-r\" since 2026-10-11 09:30 UTC, open",
		"Alerts:\n7 escalation cap \"t-r\" since 2026-10-11 09:30 UTC, open\n6 supervisor trip detector \"t-m\" since 2026-10-10 08:00 UTC, verdict noise by sebastian\n" +
			"5 escalation agent \"t-e\" since 2026-10-09 07:00 UTC, verdict same_cause by sebastian, same cause as #11\n" +
			"4 escalation agent \"t-m\" since 2026-10-08 06:00 UTC, verdict same_cause by sebastian, same cause as t-n",
		resources,
		"Projects (2):\n" +
			"ai-software-factory-code (sf/code): objects seed; process maintenance; merge rule human; made by the infra repository and the seed; GitHub export none; " + defaultPoolRead() + "\n" +
			"ready-app (ready/app): objects factory; process none; merge rule auto; ready since 2026-10-11 09:30 UTC; GitHub export acme/ready (mirror, mirrored); " + defaultPoolRead(),
		"Policy version 4 (commit c9d98bb0aa11).\nLimits and budgets:\n" +
			"  task budget: 2.00 EUR default, 5.00 EUR maximum\n  sessions per card: 3\n  agent time: 20m0s\n  check-in: none\n" +
			"  check-in calls per conversation: 20\n  supervisor timeout: 6m0s\n  returns before the stronger model: 1\n  steps per session: 200\n" +
			"  identical calls before a nudge: 3, nudges: 1\n  identical calls that trip the supervisor: 4\n" +
			"  day cap: 20.00 EUR\n  month cap: 50.00 EUR\n  project demo-app month cap: 25.00 EUR\n  project infra month cap: 10.00 EUR\n" +
			"  project demo-app " + defaultPoolRead() + "\n  project infra " + defaultPoolRead() + "\n  project linkshort " + defaultPoolRead() + "\n" +
			"Risk classes (most severe first, default normal):\n  high: requires_approval, migration\n  normal: auto\n" +
			"  internal/factoryd/migrations/**, deploy/** -> high\n" +
			"Approvers:\n  factory: sebastian\n  linkshort: alice",
		"By day 2026-10-01 to 2026-10-11, EUR:\n  2026-10-11 1.70 (model 1.50, tool 0.20)\n  2026-10-10 0.60 (model 0.50, tool 0.10)\ntotal: 2.30 EUR",
		"By card 2026-10-01 to 2026-10-11, EUR:\n  t-r 1.50\n  t-m 0.80\ntotal: 2.30 EUR",
		"By tier 2026-10-01 to 2026-10-11, EUR:\n  big 1.50\n  small 0.50\n  tool 0.30\ntotal: 2.30 EUR",
	})
	equal(t, "the ledger's window", []string{r.ledger.from.Format(time.DateOnly), r.ledger.to.Format(time.DateOnly)},
		[]string{time.Now().UTC().Format("2006-01") + "-01", time.Now().UTC().Format(time.DateOnly)})

	r.ledger.approvers = []string{"alice"}
	r.alerts.rows, r.resources.rows = nil, nil
	equal(t, "a writer's reads", reads(t, r, g, "alerts", `{"state":"all"}`, "resources", `{}`), []string{"No alerts.", "No commissioned resources."})
	pageFixture(r)
	equal(t, "a writer's resources", reads(t, r, g, "resources", `{}`)[0], strings.Replace(resources, ", promotable", "", 1))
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
