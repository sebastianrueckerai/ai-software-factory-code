package dephealth_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/dephealth"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

// scriptedControl announces each provider probe on started and answers it with
// the next value its test sends, so the test reads the rows between two probes.
type scriptedControl struct {
	started chan struct{}
	answers chan error
}

func (c scriptedControl) Probe(ctx context.Context) error {
	select {
	case c.started <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-c.answers:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// A dependency that fails once whispers: no row says it is down. Two
// failures in a row mark it down with the error, and the next success marks it
// up at once, with a later single failure not marking it down again.
func TestADependencyIsDownAfterTwoFailuresAndUpAtTheNextSuccess(t *testing.T) {
	_, db := schematest.Empty(t, "dephealth")
	pg := &dephealth.Store{DB: db}
	fj, store := forgetest.New(t), objectstest.New(t)
	fj.AddUser("sebastian", "")
	fj.AddOrg("sf", "sebastian")
	fj.AddRepo("sf/ai-software-factory-code", map[string]string{"README.md": "# code\n"}).Private = false
	ok := func(context.Context) error { return nil }
	control := scriptedControl{make(chan struct{}), make(chan error)}
	p := &dephealth.Prober{Store: pg, Control: control,
		Objects: &objects.S3{Endpoint: store.URL, Region: store.Region, Bucket: store.Bucket, AccessKey: store.AccessKey, SecretKey: store.SecretKey, HTTP: store.Client()},
		Forgejo: &forge.Forgejo{BaseURL: fj.URL, BotUser: fj.BotUser, BotPassword: fj.BotPassword},
		Owner:   "sf", RepoName: "ai-software-factory-code", Branch: "main", PG: ok, Temporal: ok,
		Interval: time.Millisecond, SlowAfter: time.Hour, Cap: 5 * time.Second}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()
	t.Cleanup(func() { stop(); <-done })

	boom := errors.New("api is gone")
	state := func() dephealth.DependencyState {
		t.Helper()
		rows, err := pg.DependencyStates(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.Name == "provider api" {
				return r
			}
		}
		return dephealth.DependencyState{}
	}
	// a probe announces itself after the one before it wrote its rows
	step := func(answer error, check func()) {
		<-control.started
		check()
		control.answers <- answer
	}
	step(boom, func() {})
	step(boom, func() {
		if r := state(); r.Name != "" {
			t.Fatalf("after one failure: %+v, want no row", r)
		}
	})
	step(nil, func() {
		if r := state(); r.State != "down" || r.Detail != "api is gone" {
			t.Fatalf("after two failures: %s %q, want down with the error", r.State, r.Detail)
		}
	})
	step(boom, func() {
		if r := state(); r.State != "up" || r.Detail != "" {
			t.Fatalf("after the success: %s %q, want up", r.State, r.Detail)
		}
	})
	step(nil, func() {
		if r := state(); r.State != "up" {
			t.Fatalf("after one failure past the recovery: %s, want still up", r.State)
		}
	})
}
