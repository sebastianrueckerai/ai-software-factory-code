package forge_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
)

func TestPushMirrorsRoundTrip(t *testing.T) {
	f, fg := projectRepo(t)
	ctx := context.Background()
	if got, err := fg.PushMirrors(ctx, appRepo); err != nil || len(got) != 0 {
		t.Fatalf("none yet: %v %v", got, err)
	}
	if err := fg.AddPushMirror(ctx, appRepo, "https://github.com/acme/app.git", "x-access", "ghp-s3cret"); err != nil {
		t.Fatal(err)
	}
	var sent map[string]any
	for _, r := range f.Requests() {
		if r.Method == http.MethodPost {
			if err := json.Unmarshal(r.Body, &sent); err != nil {
				t.Fatal(err)
			}
		}
	}
	want := map[string]any{"remote_address": "https://github.com/acme/app.git", "remote_username": "x-access", "remote_password": "ghp-s3cret",
		"interval": "8h", "sync_on_commit": true}
	if len(sent) != len(want) {
		t.Errorf("sent %v", sent)
	}
	for k, v := range want {
		if sent[k] != v {
			t.Errorf("sent %s = %v, want %v", k, sent[k], v)
		}
	}
	got, err := fg.PushMirrors(ctx, appRepo)
	if err != nil || len(got) != 1 {
		t.Fatalf("mirrors %v %v", got, err)
	}
	m := got[0]
	if m.RemoteAddress != "https://github.com/acme/app.git" || !m.LastUpdate.IsZero() && m.LastUpdate.Year() > 1970 || m.LastError != "" || m.RemoteName == "" {
		t.Errorf("mirror %+v", m)
	}

	if err := fg.SyncPushMirrors(ctx, appRepo); err != nil {
		t.Fatal(err)
	}
	if n := f.Repo("acme/app").MirrorSyncs; n != 1 {
		t.Errorf("syncs %d", n)
	}
	if err := fg.DeletePushMirror(ctx, appRepo, m.RemoteName); err != nil {
		t.Fatal(err)
	}
	if err := fg.DeletePushMirror(ctx, appRepo, m.RemoteName); err != nil {
		t.Errorf("deleting one already gone: %v", err)
	}
	if got, _ := fg.PushMirrors(ctx, appRepo); len(got) != 0 {
		t.Errorf("mirrors %v", got)
	}
}
