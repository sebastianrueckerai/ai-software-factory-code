package forge_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func TestEnsureForkCreatesOnceAsTheBotWithActionsOff(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a": "1"})
	f.Reset()
	up := kernel.Repo{Owner: "sf", Name: "r"}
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
			err := c.EnsureFork(t.Context(), kernel.Repo{Owner: "sf", Name: "r"})
			if err == nil || !strings.Contains(err.Error(), "factory-agent/r") || !strings.Contains(err.Error(), "not a private fork of sf/r with Actions off") {
				t.Errorf("err = %v", err)
			}
		})
	}
}

func TestSyncFork(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a": "1"})
	up := kernel.Repo{Owner: "sf", Name: "r"}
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
	if err := c.SyncFork(t.Context(), kernel.Repo{Owner: "sf", Name: "absent"}); err == nil {
		t.Error("a fork that is absent: no error")
	}
}
