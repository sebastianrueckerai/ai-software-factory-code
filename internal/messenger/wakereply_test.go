package messenger_test

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

type noWorkflows struct{ factoryd.Workflows }

type noLeases struct{}

func (noLeases) LiveAddresses(context.Context) (map[string][]string, error) { return nil, nil }
func (noLeases) ClaimCommissioned(context.Context) ([]cloudres.Commissioned, error) {
	return nil, nil
}

// A wake turn's reply opens one case; a first read that would reach the
// human is read once more, on premium, and the second read ends the case
// whatever it found, so a reply never climbs twice. A read of a case with
// no read in progress is refused, and a project whose judgment budget is
// spent opens no read.
func TestAWakeReplyIsReadOnceMoreOnlyWhenItWouldReachTheHuman(t *testing.T) {
	s, ctx := pgStore(t), context.Background()
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	tree.Projects = map[string]policy.ProjectConfig{"wake-proj": {Repository: "sf/wake"}}
	v := policy.Version{ID: 7, Commit: "c7", Tree: tree}
	r, err := factoryd.NewRunner(factoryd.RunnerConfig{
		AgentNamespacePrefix: "factory-agents-", WorkerImage: "reg/worker@sha256:abc", SandboxBaseImage: "reg/sandbox-base@sha256:bcd",
		RegistryHost: "store.test", GatewayURL: "http://gateway.test", GitBaseURL: "http://git.test", Leases: noLeases{},
		Models: factoryd.ModelLadder{Start: "factory/small", Stronger: "factory/big"}, AnswerTokens: 8192, HeadroomTokens: 16384,
		EgressCanary: "example.com:443", EgressDirectIP: "192.0.2.7:443", Supervisor: factoryd.SupervisorConfig{RepetitionEvents: 24},
		Gates: &factoryd.GateWatch{}, Workflows: noWorkflows{},
		Policy:        func() policy.Version { return v },
		PolicyVersion: func(context.Context, int64) (policy.Version, bool, error) { return v, true, nil },
		LastFailure:   func(context.Context, string, string) (string, error) { return "", nil },
	}, s, nil, nil, nil, nil, &factoryd.SupervisorModel{})
	if err != nil {
		t.Fatal(err)
	}
	chat, err := s.EnsureChatTask(ctx, "wake-proj", "sf/wake", 10, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	reads := func(id int64, want int) {
		t.Helper()
		if n, err := r.WakeReplyRead(ctx, id); err != nil || n != want {
			t.Fatalf("the read in progress on case %d = %d, %v; want %d", id, n, err, want)
		}
	}
	read := func(id int64, outcome string, wantSecond bool) {
		t.Helper()
		if second, err := r.ReadWakeReply(ctx, id, outcome, "the reply asks for a decision", nil); err != nil || second != wantSecond {
			t.Fatalf("read case %d as %s = %v, %v; want %v", id, outcome, second, err, wantSecond)
		}
	}
	resolved := func(id int64) {
		t.Helper()
		if c, err := s.CaseByID(ctx, id); err != nil || c.Status != factoryd.CaseResolved {
			t.Fatalf("case %d = %s, %v; want resolved", id, c.Status, err)
		}
	}

	asked, err := r.OpenWakeReply(ctx, chat.ID, "7", "Shall I split the card?")
	if err != nil || asked == 0 {
		t.Fatalf("open the reply's case = %d, %v", asked, err)
	}
	if again, err := r.OpenWakeReply(ctx, chat.ID, "7", "Shall I split the card?"); err != nil || again != 0 {
		t.Fatalf("the same reply opened again = %d, %v; want 0", again, err)
	}
	reads(asked, 1)
	read(asked, factoryd.ReplyAsk, true)
	reads(asked, 2)
	read(asked, factoryd.ReplyAsk, false)
	reads(asked, 0)
	resolved(asked)
	if _, err := r.ReadWakeReply(ctx, asked, factoryd.ReplyAsk, "again", nil); err == nil {
		t.Fatal("a read of a case with no read in progress was taken")
	}

	handled, err := r.OpenWakeReply(ctx, chat.ID, "8", "Done: the card is split.")
	if err != nil || handled == 0 {
		t.Fatalf("open the second reply's case = %d, %v", handled, err)
	}
	read(handled, factoryd.ReplyHandled, false)
	resolved(handled)

	if _, err := s.DB().ExecContext(ctx, `UPDATE tasks SET spent_eur = budget_eur WHERE id = $1`, chat.ID); err != nil {
		t.Fatal(err)
	}
	if id, err := r.OpenWakeReply(ctx, chat.ID, "9", "Shall I merge?"); err != nil || id != 0 {
		t.Fatalf("a reply on a spent judgment budget = %d, %v; want 0", id, err)
	}
	cases, err := s.OpenCasesOf(ctx, chat.ID)
	if err != nil || len(cases) != 0 {
		t.Fatalf("open cases = %+v, %v; want none: the spent budget's case is withdrawn", cases, err)
	}
}
