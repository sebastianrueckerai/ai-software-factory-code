package projects_test

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

const schemaMergePath = "POST " + schemaAPI + schemaUp + "/pulls/{n}/merge"

// schemaStarted records the cards whose workflow starts; the rest of
// Temporal's Workflows is nil.
type schemaStarted struct {
	factoryd.Workflows
	mu      sync.Mutex
	started []string
}

func (w *schemaStarted) Start(_ context.Context, id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.started = append(w.started, id)
	return nil
}

func (w *schemaStarted) ids() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.started)
}

// schemaCardRig is a schema world whose copier files cards: its store holds
// the project of the configuration repository, with agents or none.
type schemaCardRig struct {
	*schemaWorld
	store *factoryd.PGStore
	wf    *schemaStarted
	tl    *factoryd.Timeline
	cards *factoryd.Intake
}

var schemaBudget = policy.Budget{TaskDefaultEUR: 2, PlanEUR: 2, TaskMaxEUR: 5, DayEUR: 20, MonthEUR: 50}

func newSchemaCardRig(t *testing.T, agents bool) *schemaCardRig {
	t.Helper()
	w := newSchemaWorld(t, func(main map[string]string) { main["factory/schema/policy.schema.json"] = "{}\n" })
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	if agents {
		files["projects/ai-software-factory-infra.yaml"] = []byte(policy.Header("projects/ai-software-factory-infra.yaml") +
			"\nrepository: sf/ai-software-factory-infra\nmerge_rule: human\nobjects: seed\nagents: coder\nprocess: maintenance\n" +
			"tokens: {read: forgejo-ci-registrar, actions: forgejo-ci-registrar, merge: forgejo-merge, gate: forgejo-gate, chat: forgejo-chat}\n")
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	store := pgStore(t, "schema", "TRUNCATE projects, policy_activations, policy_versions, tasks, alerts, events, intake_events RESTART IDENTITY CASCADE")
	if _, _, err := store.RecordPolicy(t.Context(), "c1", tree); err != nil {
		t.Fatal(err)
	}
	o := objectstest.New(t)
	tl := &factoryd.Timeline{Objects: &objects.S3{Endpoint: o.URL, Region: o.Region, Bucket: o.Bucket, AccessKey: o.AccessKey, SecretKey: o.SecretKey,
		HTTP: &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}},
		Store: store, Events: store}
	wf := &schemaStarted{}
	w.client.PublicURL = "https://git.example"
	if _, err := w.client.EnsureLabels(t.Context(), "sf", "ai-software-factory-infra", factoryd.BootLabels); err != nil {
		t.Fatal(err)
	}
	r := &schemaCardRig{schemaWorld: w, store: store, wf: wf, tl: tl,
		cards: &factoryd.Intake{Store: store, Forgejo: w.client, Workflows: wf, BotUser: w.forge.BotUser, Timeline: tl}}
	w.copier.Store, w.copier.Workflows, w.copier.Timeline, w.copier.Cards = store, wf, tl, r.cards
	w.copier.Budget = func() policy.Budget { return schemaBudget }
	return r
}

// allowMerge lets Forgejo merge: the bot's own merge of a schema pull
// request then succeeds.
func (r *schemaCardRig) allowMerge() { r.forge.Unhandle(schemaMergePath) }

// cardsOf are the cards of source schema-copy, by id.
func (r *schemaCardRig) cardsOf(t *testing.T) []kernel.Task {
	t.Helper()
	var out []kernel.Task
	for _, status := range []string{"queued", "running", "in-review", "waiting-human", "waiting-agent", "closed", "done"} {
		tasks, err := r.store.ListTasksByStatus(t.Context(), status)
		if err != nil {
			t.Fatal(err)
		}
		for _, task := range tasks {
			if task.Source == kernel.SourceSchemaCopy {
				out = append(out, task)
			}
		}
	}
	slices.SortFunc(out, func(a, b kernel.Task) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// card is the one card of source schema-copy.
func (r *schemaCardRig) card(t *testing.T) kernel.Task {
	t.Helper()
	cards := r.cardsOf(t)
	if len(cards) != 1 {
		t.Fatalf("cards %+v, want the one of source %s", cards, kernel.SourceSchemaCopy)
	}
	return cards[0]
}

// asked is the newest question_asked event of card id.
func (r *schemaCardRig) asked(t *testing.T, id string) kernel.Event {
	t.Helper()
	events, err := r.store.TaskEventsOfKind(t.Context(), id, kernel.EventQuestionAsked, 10)
	if err != nil || len(events) == 0 {
		t.Fatalf("question_asked events of %s: %v, %v", id, events, err)
	}
	return events[0]
}

// issues are the plain issues of the configuration repository.
func (r *schemaCardRig) issues() []string {
	var out []string
	for _, is := range r.forge.Repo(schemaUp).Issues {
		if is.Pull == nil {
			out = append(out, is.Title)
		}
	}
	return out
}

// The pass that opens the schema pull request files a card of source schema-copy for it: the pull
// request set, its issue on the configuration repository, the policy's task budget and the direct
// track's class, its workflow started.
func TestASchemaPassFilesAnAgentCardForItsPullRequest(t *testing.T) {
	r := newSchemaCardRig(t, true)
	r.sync(t)
	card := r.card(t)
	if card.PRNumber != 1 || card.IssueNumber != 2 {
		t.Fatalf("card = %+v, want pull request #1 and its issue #2 linked", card)
	}
	if card.Status != "queued" || card.Kind != "agent" || card.Track != policy.TrackDirect || card.Process != "" ||
		!slices.Equal(card.RequiredCapabilities, []string{policy.ClassCoder}) {
		t.Fatalf("card = %+v, want a queued card of the direct track's class with no process, like a roll", card)
	}
	if card.BudgetEUR != 2 || card.RiskClass != "standard" {
		t.Fatalf("card = %+v, want the policy's task default of 2 EUR", card)
	}
	if card.Repository != schemaUp || card.SHA != schemaBuild ||
		!strings.HasPrefix(card.Objective, "Copy the changed schemas to "+schemaUp+"\n\nThe factory opened pull request [#1]") ||
		!strings.Contains(card.Objective, "what build "+schemaBuild+" carries") {
		t.Fatalf("card = %+v, want it on %s naming this build", card, schemaUp)
	}
	if got := r.wf.ids(); !slices.Equal(got, []string{card.ID}) {
		t.Fatalf("started %v, want the card's workflow once", got)
	}
	var issue = r.forge.Repo(schemaUp).Issues[1]
	wantBody := "Why: A new build changed the configuration schemas, and their copies in sf/ai-software-factory-infra no longer match.\n\n" +
		"Summary: A pull request that writes the changed schemas into their copies. The policy check runs on it, and its merge makes the copies match the build.\n\n---\n\n" +
		"The factory opened pull request [#1](" + r.forge.URL + "/sf/ai-software-factory-infra/pulls/1) on sf/ai-software-factory-infra: " +
		"main's copies of the generated schemas and the upstream lists differ from what build 0123456789ab carries.\n\n" +
		"Files: factory/schema/policy.schema.json\n\n"
	if issue.Pull != nil || !strings.HasPrefix(issue.Body, wantBody) {
		t.Fatalf("issue %d body = %q, want it to name pull request #1 and the file it writes", issue.Number, issue.Body)
	}
	if !slices.Contains(issue.Labels, "state/queued") {
		t.Fatalf("issue labels %v, want the state mirrored", issue.Labels)
	}
}

// A schema pull request that Forgejo reports mergeable, whose head has no check and changes the
// build's copies alone, is merged with no card. The bot merges it at the head it checked, and the
// next boot opens nothing and files nothing.
func TestASchemaPassMergesItsOwnPullRequest(t *testing.T) {
	r := newSchemaCardRig(t, false)
	r.allowMerge()
	r.sync(t)
	r.sync(t)
	if cards := r.cardsOf(t); len(cards) != 0 || len(r.wf.ids()) != 0 || len(r.issues()) != 0 {
		t.Fatalf("cards %+v, started %v, issues %v; want none", cards, r.wf.ids(), r.issues())
	}
	pulls := r.pulls()
	if len(pulls) != 1 || pulls[0].State != "closed" || !pulls[0].Pull.Merged || pulls[0].Pull.MergedBy != r.forge.BotUser {
		t.Fatalf("pull requests %+v, want the one merged by the bot", pulls)
	}
	if got := r.forge.Message(schemaUp, pulls[0].Pull.MergeCommit); !strings.Contains(got, "Schema copies for 0123456789ab\n\nFactory-Role: schema-copy") {
		t.Fatalf("merge message %q, want the pull request's title and the schema-copy role", got)
	}
	if got, _ := r.forge.File(schemaUp, "main", "factory/schema/policy.schema.json"); got != string(r.schemas["policy.schema.json"]) {
		t.Fatal("main's copy of policy.schema.json is not the build's after the merge")
	}
	if got := schemaCount(r.forge.Calls(), "POST "+schemaAPI+schemaUp+"/pulls basic factory-agent"); got != 1 {
		t.Fatalf("pull requests opened %d times, want once", got)
	}
}

// ownPull is the bot's open schema pull request of this build, whose branch holds the build's copy
// of the policy schema and its commit file, and extra besides: the pass finds it and lands it.
func (r *schemaCardRig) ownPull(t *testing.T, extra map[string]string) {
	t.Helper()
	files := map[string]string{"factory/schema/policy.schema.json": string(r.schemas["policy.schema.json"]), "factory/schema/commit": stampCommit(r.mine)}
	maps.Copy(files, extra)
	r.botFork(t, schemaBranch, files)
	r.forge.AddPull(schemaUp, schemaFork, schemaBranch, "main", r.forge.BotUser, schemaTitle)
}

// The factory merges its schema pull request only where every check holds, and each refusal leaves
// it to a human. The human card is filed with the refusal in its info. A pull request that changes
// another file or other bytes is not merged. Forgejo's waits are long, so the clock is a bubble's.
func TestASchemaPassLeavesARefusedMergeToAHuman(t *testing.T) {
	head := func(r *schemaCardRig) string { return textutil.ShortSHA(r.forge.Branch(schemaFork, schemaBranch)) }
	for _, tc := range []struct {
		name    string
		extra   map[string]string
		set     func(r *schemaCardRig)
		tried   bool
		refusal func(r *schemaCardRig) string
	}{
		{"not mergeable", nil, func(r *schemaCardRig) {
			r.forge.Commit(schemaUp, "main", "main moved", map[string]string{"factory/schema/policy.schema.json": "{\"moved\": 1}\n"})
		}, false, func(*schemaCardRig) string {
			return "Forgejo still reported pull request #1 as not mergeable after 10s"
		}},
		{"a failing check", nil, func(r *schemaCardRig) {
			r.forge.AddStatus(schemaUp, r.forge.Branch(schemaFork, schemaBranch), "config-check", "failure")
		}, false, func(r *schemaCardRig) string {
			return "the check “config-check” of its head " + head(r) + " has the state failure"
		}},
		{"a pending check", nil, func(r *schemaCardRig) {
			sha := r.forge.Branch(schemaFork, schemaBranch)
			r.forge.AddStatus(schemaUp, sha, "lint", "success")
			r.forge.AddStatus(schemaUp, sha, "config-check", "pending")
		}, false, func(r *schemaCardRig) string {
			return "the check “config-check” of its head " + head(r) + " has the state pending"
		}},
		{"Forgejo's refusal", nil, func(r *schemaCardRig) {
			r.forge.Fail(schemaMergePath, http.StatusMethodNotAllowed, `{"message":"Not allowed to merge"}`)
		}, true, func(*schemaCardRig) string {
			return `the bot's merge failed: forgejo POST /api/v1/repos/sf/ai-software-factory-infra/pulls/1/merge: forgejo: refused: status 405: {"message":"Not allowed to merge"}`
		}},
		{"a list of other bytes", map[string]string{"upstream-files.txt": "other\n"}, nil, false,
			func(r *schemaCardRig) string {
				return "upstream-files.txt at its head " + head(r) + " is not the copy of build 0123456789ab"
			}},
		{"a foreign file at the root", map[string]string{"README.md": "x\n"}, nil, false,
			func(*schemaCardRig) string { return "it changes README.md besides the copies of build 0123456789ab" }},
		{"a foreign file", map[string]string{"factory/policy.yaml": "version: 2\n"}, nil, false,
			func(*schemaCardRig) string {
				return "it changes factory/policy.yaml besides the copies of build 0123456789ab"
			}},
		{"a copy of other bytes", map[string]string{"factory/schema/policy.schema.json": "{\"x\": 1}\n"}, nil, false,
			func(r *schemaCardRig) string {
				return "factory/schema/policy.schema.json at its head " + head(r) + " is not the copy of build 0123456789ab"
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// the servers stand outside the bubble, whose clock waits for no listener; a
			// connection left idle is no durable block either
			r := newSchemaCardRig(t, false)
			r.client.HTTP = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
			r.allowMerge()
			r.ownPull(t, tc.extra)
			if tc.set != nil {
				tc.set(r)
			}
			r.forge.Reset()
			synctest.Test(t, func(t *testing.T) {
				if err := r.copier.SyncOnce(t.Context(), 1, 0); err != nil {
					t.Fatal(err)
				}
				card := r.card(t)
				if card.Kind != "human" || card.PRNumber != 1 {
					t.Fatalf("card %+v, want the human card of pull request #1", card)
				}
				want := "The factory opened the pull request and did not merge it itself: " + tc.refusal(r) + ". A human merges it. " +
					"The pull request: https://git.example/sf/ai-software-factory-infra/pulls/1\n\n" +
					"Read its change, then merge it or close it, on the card or in Forgejo: either ends this card."
				if info := r.asked(t, card.ID).Detail["info"]; info != want {
					t.Fatalf("info %q,\nwant %q", info, want)
				}
				tried := schemaCount(r.forge.Calls(), "POST "+schemaAPI+schemaUp+"/pulls/1/merge basic factory-agent")
				if pr := r.pulls()[0]; tried != map[bool]int{true: 1}[tc.tried] || pr.State != "open" || pr.Pull.Merged {
					t.Fatalf("merge tried %d times, pull request %s; want tried %v, #1 open and not merged", tried, pr.State, tc.tried)
				}
			})
		})
	}
}
