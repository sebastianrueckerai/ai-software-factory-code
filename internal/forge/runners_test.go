package forge_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
)

func TestARegisteredRunnerIsEphemeralAndHandsBackItsSecretOnce(t *testing.T) {
	f, c := actionsForge(t)
	ctx := context.Background()

	reg, err := c.RegisterCIRunner(ctx, actionsRepo, actionsToken, "spawn-17")
	if err != nil {
		t.Fatal(err)
	}
	if reg.ID == 0 || reg.UUID == "" || reg.Secret == "" {
		t.Fatalf("registration = %+v, want an id, a uuid and a secret", reg)
	}
	var sent struct {
		Name      string `json:"name"`
		Ephemeral bool   `json:"ephemeral"`
	}
	reqs := f.Requests()
	last := reqs[len(reqs)-1]
	if last.Method != http.MethodPost || last.Auth != "token "+actionsToken {
		t.Errorf("request = %s, want a POST with the repository token", last)
	}
	if err := json.Unmarshal(last.Body, &sent); err != nil || sent.Name != "spawn-17" || !sent.Ephemeral {
		t.Errorf("body = %s (%v), want name spawn-17 and ephemeral", last.Body, err)
	}

	refs, err := c.ListCIRunners(ctx, actionsRepo, actionsToken)
	if err != nil {
		t.Fatal(err)
	}
	if want := []forge.CIRunnerRef{{ID: reg.ID, Name: "spawn-17", RepoID: 1}}; !slices.Equal(refs, want) {
		t.Errorf("listed runners = %+v, want %+v", refs, want)
	}
	if strings.Contains(string(mustMarshal(t, refs)), reg.Secret) {
		t.Error("the listing carries the registration secret")
	}
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
