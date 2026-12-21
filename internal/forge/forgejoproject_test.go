package forge_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
)

const gateKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGateReadOnlyKey"

func TestAReadOnlyDeployKeySendsReadOnlyTrue(t *testing.T) {
	f, fg := projectRepo(t)
	ctx := context.Background()
	id, err := fg.AddDeployKey(ctx, appRepo, "factory-read-gate", gateKey, true)
	if err != nil {
		t.Fatal(err)
	}
	keys := f.Repo("acme/app").Keys
	if len(keys) != 1 || keys[0].ID != id {
		t.Errorf("stored keys %+v for returned id %d, want the one key with that id", keys, id)
	}
	var sent struct {
		Title    string `json:"title"`
		Key      string `json:"key"`
		ReadOnly bool   `json:"read_only"`
	}
	last := f.Requests()[len(f.Requests())-1]
	if last.Method != http.MethodPost || last.Path != "/api/v1/repos/acme/app/keys" || last.Auth != "token "+projectsToken {
		t.Errorf("request = %s, want a POST of acme/app/keys with the projects token", last)
	}
	if err := json.Unmarshal(last.Body, &sent); err != nil || sent.Title != "factory-read-gate" || sent.Key != gateKey || !sent.ReadOnly {
		t.Errorf("body = %s (%v), want the gate title, the key and read_only true", last.Body, err)
	}
}
