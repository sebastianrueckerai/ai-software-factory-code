package forge_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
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

func TestPushMirrorsReadEveryPageAndKeepTheTimes(t *testing.T) {
	f, fg := projectRepo(t)
	ctx := context.Background()
	{
		r := f.Repo("acme/app")
		for i := range 60 {
			r.Mirrors = append(r.Mirrors, forgetest.PushMirror{RemoteName: fmt.Sprintf("m%d", i), RemoteAddress: "https://github.com/acme/app.git", LastUpdate: "1970-01-01T00:00:00Z"})
		}
		r.Mirrors[1].LastUpdate = "2026-10-11T09:00:00Z"
		r.Mirrors[1].LastError = "remote: Invalid username or token."
		r.Mirrors[2].RemoteAddress = "https://u:ghp-s3cret@github.com/acme/other.git"
	}
	got, err := fg.PushMirrors(ctx, appRepo)
	if err != nil || len(got) != 60 {
		t.Fatalf("mirrors %d %v, want 60 across two pages", len(got), err)
	}
	if want := time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC); !got[1].LastUpdate.Equal(want) || got[1].LastError != "remote: Invalid username or token." {
		t.Errorf("second %+v", got[1])
	}
	if got[2].RemoteAddress != "https://github.com/acme/other.git" {
		t.Errorf("a login stayed in the address: %q", got[2].RemoteAddress)
	}
}

func TestPushMirrorsRefuseAWriterWhoIsNoAdmin(t *testing.T) {
	f, fg := projectRepo(t)
	ctx := context.Background()
	f.Grant("acme/app", "dev", "write")
	f.AddToken("dev-tok", "dev")
	fg.ProjectsToken = "dev-tok"
	if err := fg.AddPushMirror(ctx, appRepo, "https://github.com/acme/app.git", "u", "t"); !errors.Is(err, factoryd.ErrRefused) {
		t.Errorf("add: %v", err)
	}
	if _, err := fg.PushMirrors(ctx, appRepo); !errors.Is(err, factoryd.ErrRefused) {
		t.Errorf("list: %v", err)
	}
	if err := fg.SyncPushMirrors(ctx, appRepo); !errors.Is(err, factoryd.ErrRefused) {
		t.Errorf("sync: %v", err)
	}
}
