package forge_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
)

func TestForkIsOwnedByTheBot(t *testing.T) {
	_, c := newForge(t)
	if got := c.Fork(factoryd.Repo{Owner: "sf", Name: "r"}); got != (factoryd.Repo{Owner: "factory-agent", Name: "r"}) {
		t.Errorf("Fork = %v", got)
	}
}

func TestEnsureForkCreatesOnceAsTheBotWithActionsOff(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a": "1"})
	f.Reset()
	up := factoryd.Repo{Owner: "sf", Name: "r"}
	for range 2 {
		if err := c.EnsureFork(t.Context(), up); err != nil {
			t.Fatal(err)
		}
	}
	fork := f.Repo("factory-agent/r")
	if fork == nil || !fork.Fork || fork.Parent != "sf/r" || !fork.Private || fork.HasActions {
		t.Fatalf("fork = %+v, want a private fork of sf/r with Actions off", fork)
	}
	want := []string{
		"POST /api/v1/repos/sf/r/forks",
		"PATCH /api/v1/repos/factory-agent/r",
	}
	got := f.Calls()
	if len(got) != len(want) {
		t.Fatalf("calls = %v, want %v and nothing on the second run", got, want)
	}
	for i := range want {
		if !strings.HasPrefix(got[i], want[i]) || !strings.Contains(got[i], "factory-agent") {
			t.Errorf("call %d = %q, want %q as the bot", i, got[i], want[i])
		}
	}
}

func TestEnsureForkRefusesWhatIsNotItsPrivateFork(t *testing.T) {
	for name, make := range map[string]func(f *forgetest.Forgejo){
		"not a fork": func(f *forgetest.Forgejo) { f.AddRepo("factory-agent/r", nil) },
		"other parent": func(f *forgetest.Forgejo) {
			f.AddRepo("else/r", nil)
			r := f.AddRepo("factory-agent/r", nil)
			r.Fork, r.Parent = true, "else/r"
		},
		"public": func(f *forgetest.Forgejo) {
			r := f.AddRepo("factory-agent/r", nil)
			r.Fork, r.Parent, r.Private, r.HasActions = true, "sf/r", false, false
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, c := newForge(t)
			newRepo(t, f, "sf/r", map[string]string{"a": "1"})
			make(f)
			err := c.EnsureFork(t.Context(), factoryd.Repo{Owner: "sf", Name: "r"})
			if err == nil || !strings.Contains(err.Error(), "factory-agent/r") || !strings.Contains(err.Error(), "not a private fork of sf/r with Actions off") {
				t.Errorf("err = %v", err)
			}
		})
	}
}

func TestEnsureForkSwitchesActionsOffOfAnExistingFork(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a": "1"})
	r := f.AddRepo("factory-agent/r", nil)
	r.Fork, r.Parent, r.Private, r.HasActions = true, "sf/r", true, true
	if err := c.EnsureFork(t.Context(), factoryd.Repo{Owner: "sf", Name: "r"}); err != nil {
		t.Fatal(err)
	}
	if f.Repo("factory-agent/r").HasActions {
		t.Error("Actions stayed on")
	}
}

func TestEnsureForkOfAnUpstreamTheBotCannotReadFails(t *testing.T) {
	f, c := newForge(t)
	f.AddRepo("sf/hidden", nil)
	err := c.EnsureFork(t.Context(), factoryd.Repo{Owner: "sf", Name: "hidden"})
	if err == nil {
		t.Fatal("no error")
	}
	if f.Repo("factory-agent/hidden") != nil {
		t.Error("made a fork of a repository the bot cannot read")
	}
}

func TestSyncFork(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a": "1"})
	up := factoryd.Repo{Owner: "sf", Name: "r"}
	if err := c.EnsureFork(t.Context(), up); err != nil {
		t.Fatal(err)
	}
	fork := c.Fork(up)
	f.Reset()
	if err := c.SyncFork(t.Context(), fork); err != nil || len(f.Calls()) != 0 {
		t.Errorf("an up-to-date fork: %v, calls %v; want no sync request", err, f.Calls())
	}
	main2 := f.Commit("sf/r", "main", "moves", map[string]string{"a": "2"})
	if err := c.SyncFork(t.Context(), fork); err != nil {
		t.Fatal(err)
	}
	if got := f.Branch("factory-agent/r", "main"); got != main2 {
		t.Errorf("fork main = %q, want %s", got, main2)
	}
	if err := c.SyncFork(t.Context(), factoryd.Repo{Owner: "sf", Name: "absent"}); err == nil {
		t.Error("a fork that is absent: no error")
	}
}

func TestSyncForkStatesWhatBlocksIt(t *testing.T) {
	f, c := newForge(t)
	f.Handle("GET /api/v1/repos/factory-agent/r/sync_fork", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"allowed":false,"commits_behind":3}`))
	})
	err := c.SyncFork(t.Context(), factoryd.Repo{Owner: "factory-agent", Name: "r"})
	if err == nil || !strings.Contains(err.Error(), "factory-agent/r is 3 commits behind its upstream and cannot be synced") {
		t.Errorf("err = %v", err)
	}
	f.Handle("GET /api/v1/repos/factory-agent/odd/sync_fork", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`[`)) })
	if err := c.SyncFork(t.Context(), factoryd.Repo{Owner: "factory-agent", Name: "odd"}); err == nil || !strings.Contains(err.Error(), "forgejo sync_fork factory-agent/odd") {
		t.Errorf("a broken answer: %v", err)
	}
}
