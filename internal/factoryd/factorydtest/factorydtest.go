// Package factorydtest is the test kit of the rigs that build the engine:
// the store on the package's emptied database and the RunnerConfig they
// share.
package factorydtest

import (
	"context"
	"database/sql"
	"strings"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

var (
	mu     sync.Mutex
	stores = map[*sql.DB]*factoryd.PGStore{}
)

// Store is the store on schematest.Empty's database of name, with a seal
// key set. The binary opens it once per database, since an open runs the
// migration check; no test closes it.
func Store(t testing.TB, name string) *factoryd.PGStore {
	t.Helper()
	dsn, db := schematest.Empty(t, name)
	mu.Lock()
	defer mu.Unlock()
	s := stores[db]
	if s == nil {
		var err error
		if s, err = factoryd.OpenStore(context.Background(), dsn); err != nil {
			t.Fatal(err)
		}
		stores[db] = s
	}
	s.SetSealKey([]byte("0123456789abcdef0123456789abcdef"))
	return s
}

// Config is a RunnerConfig that factoryd.NewRunner takes, with inForce as
// the policy in force and the one version known, no leases, no gate
// waits, no last failure, and workflows a rig sets when its runner starts
// or signals one. A rig edits what it needs before NewRunner.
func Config(inForce func() policy.Version) factoryd.RunnerConfig {
	return factoryd.RunnerConfig{
		AgentNamespacePrefix: "factory-agents-",
		WorkerImage:          "reg/worker@sha256:abc",
		GateImage:            "reg/gate@sha256:abc",
		RegistryHost:         "store.test",
		GatewayURL:           "http://factory-gateway.factory.svc.cluster.local:8081",
		GitBaseURL:           "http://forgejo-http.forgejo.svc.cluster.local:3000",
		WorkerPort:           harness.MessagePort,
		Models:               activityio.ModelLadder{Start: "factory/small", Stronger: "factory/big"},
		AnswerTokens:         8192,
		HeadroomTokens:       16384,
		EgressCanary:         "example.com:443",
		EgressDirectIP:       "192.0.2.7:443",
		Supervisor:           factoryd.SupervisorConfig{RepetitionEvents: 24},
		Leases:               noLeases{},
		Gates:                &factoryd.GateWatch{},
		Policy:               inForce,
		PolicyVersion: func(_ context.Context, id int64) (policy.Version, bool, error) {
			v := inForce()
			return v, id == v.ID, nil
		},
		Workflows:   noWorkflows{},
		LastFailure: func(context.Context, string, string) (string, error) { return "", nil },
	}
}

type noLeases struct{}

func (noLeases) LiveAddresses(context.Context) (map[string][]string, error)         { return nil, nil }
func (noLeases) ClaimCommissioned(context.Context) ([]cloudres.Commissioned, error) { return nil, nil }

// noWorkflows fails a test that reaches it with a nil-interface panic.
type noWorkflows struct{ factoryd.Workflows }

// StaleStore reads task ID as Status, as an attempt read it before
// another attempt moved it.
type StaleStore struct {
	*factoryd.PGStore
	ID, Status string
}

func (s StaleStore) Task(ctx context.Context, id string) (kernel.Task, bool, error) {
	t, ok, err := s.PGStore.Task(ctx, id)
	if id == s.ID {
		t.Status = s.Status
	}
	return t, ok, err
}

// DieBeforeRow makes each filing of an agent card die between its issue and
// its row until revive: the row's insert fails, and the issue stays open, as
// no dead process closes it.
func DieBeforeRow(t testing.TB, s *factoryd.PGStore, f *forgetest.Forgejo) (revive func()) {
	t.Helper()
	const closes = "PATCH /api/v1/repos/{owner}/{repo}/issues/{n}"
	exec := func(q string) {
		t.Helper()
		if _, err := s.DB().ExecContext(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE FUNCTION die_before_row() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'the filing died'; END $$`)
	exec(`CREATE TRIGGER die_before_row BEFORE INSERT ON tasks FOR EACH ROW WHEN (NEW.kind = 'agent') EXECUTE FUNCTION die_before_row()`)
	f.Fail(closes, 500, `{"message":"the filing died"}`)
	revive = func() {
		f.Unhandle(closes)
		exec(`DROP FUNCTION IF EXISTS die_before_row() CASCADE`)
	}
	t.Cleanup(revive)
	return revive
}

// StrandedIssues are the issues of repo that an agent card's filing wrote,
// each with its card's id in its last line.
func StrandedIssues(f *forgetest.Forgejo, repo string) []*forgetest.Issue {
	var out []*forgetest.Issue
	for _, is := range f.Repo(repo).Issues {
		if is.Pull == nil && strings.Contains(is.Body, "\n\n<!-- factoryd card t-") {
			out = append(out, is)
		}
	}
	return out
}

// WantOneFiling checks that repo holds one agent card of source, on the one
// issue an agent card's filing wrote there, and events card_created rows of
// it, and answers the card.
func WantOneFiling(t testing.TB, s *factoryd.PGStore, f *forgetest.Forgejo, repo, source string, events int) kernel.Task {
	t.Helper()
	var rows, filed int
	var id string
	var issue int64
	if err := s.DB().QueryRowContext(context.Background(), `SELECT count(*), coalesce(min(id), ''), coalesce(min(issue_number), 0) FROM tasks
		WHERE repository = $1 AND source = $2 AND kind = 'agent'`, repo, source).Scan(&rows, &id, &issue); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().QueryRowContext(context.Background(), `SELECT count(*) FROM events WHERE task_id = $1 AND kind = $2`, id, kernel.EventCardCreated).Scan(&filed); err != nil {
		t.Fatal(err)
	}
	issues := StrandedIssues(f, repo)
	if rows != 1 || filed != events || len(issues) != 1 || issues[0].Number != issue || !strings.HasSuffix(issues[0].Body, "<!-- factoryd card "+id+" -->") || issues[0].State != "open" {
		t.Fatalf("%d cards of source %s, the first %s on #%d, %d card_created rows, %d issues; want one card on the one issue that names it, and %d rows", rows, source, id, issue, filed, len(issues), events)
	}
	k, _, err := s.Task(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// WantStranded checks that the dead filing left one issue on repo and no
// agent card of source.
func WantStranded(t testing.TB, s *factoryd.PGStore, f *forgetest.Forgejo, repo, source string) {
	t.Helper()
	var rows int
	if err := s.DB().QueryRowContext(context.Background(), `SELECT count(*) FROM tasks WHERE repository = $1 AND source = $2 AND kind = 'agent'`, repo, source).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if issues := StrandedIssues(f, repo); rows != 0 || len(issues) != 1 {
		t.Fatalf("after the dead filing %d cards of source %s and %d issues; want its issue alone", rows, source, len(issues))
	}
}
