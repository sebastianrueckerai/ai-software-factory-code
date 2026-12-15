package session_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
)

// The snapshot is the session's compact restart state in Postgres: the
// findings a resumed session continues from.
func TestARecorderSnapshotGoesToPostgres(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "fix it", Repository: repo, SHA: "abc123", BudgetEUR: 2, Track: "direct"})
	r, err := factoryd.NewSessionRecorder(ctx, w.pg.PGStore, w.s3, redact.New(), "t1", "s1", "", "factory/small")
	if err != nil {
		t.Fatal(err)
	}
	findings := []string{"repo cloned at abc123", "go test ./... green"}
	restart := []byte(`{"todo":["finish store"]}`)
	if err := r.Snapshot(ctx, findings, restart); err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	sess, ok, err := w.pg.Session(ctx, "s1")
	if err != nil || !ok {
		t.Fatalf("Session = (%v, %v)", ok, err)
	}
	if strings.Join(sess.Findings, "|") != "repo cloned at abc123|go test ./... green" {
		t.Fatalf("session findings = %v", sess.Findings)
	}
	// the restart_state column is jsonb: it answers the same JSON, its own
	// spacing apart
	var kept, want any
	if err := json.Unmarshal(sess.RestartState, &kept); err != nil {
		t.Fatalf("restart state is no JSON: %v (%q)", err, sess.RestartState)
	}
	if err := json.Unmarshal(restart, &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(kept, want) {
		t.Fatalf("restart state = %q, want %q", sess.RestartState, restart)
	}
}

// Every string of an event's detail is scrubbed before it is kept: keys
// vanish from tool results, arguments and command output, and the
// reasoning so far comes back scrubbed and is not kept at all.
func TestARecorderMasksSecretsBeforeItStores(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	r, err := factoryd.NewSessionRecorder(ctx, w.pg.PGStore, w.s3, redact.New(), "t1", "s1", "", "factory/small")
	if err != nil {
		t.Fatal(err)
	}
	key := "sk-abcdefghijklmnop1234"
	hash := strings.Repeat("ab", 32)
	for _, ev := range []harness.Event{
		{Kind: harness.EventToolCall, Detail: map[string]any{"tool": "task", "result": "found it, key " + key, "args": map[string]any{"prompt": "use " + key}, "args_sha256": hash}},
		{Kind: harness.EventCommand, Detail: map[string]any{"command": "env", "output": "TOKEN=" + key + "\n"}},
		{Kind: harness.EventToolCall, Detail: map[string]any{"tool": "task", "result": "found 3 files"}},
	} {
		if _, err := r.Record(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	got := string(r.Transcript())
	if strings.Contains(got, key) {
		t.Fatalf("a key shape reached the record: %s", got)
	}
	masked := redact.New().String(key)
	for _, want := range []string{`"result":"found it, key ` + masked + `"`, `"prompt":"use ` + masked + `"`, `"output":"TOKEN=` + masked + `\n"`, `"result":"found 3 files"`, `"args_sha256":"` + hash + `"`} {
		if !strings.Contains(got, want) {
			t.Fatalf("record lacks %s:\n%s", want, got)
		}
	}
	if stored, ok := w.store.Object("sessions/t1/s1.jsonl"); !ok || string(stored) != got {
		t.Fatal("the stored object differs from the transcript")
	}
	kept, err := r.Record(ctx, harness.Event{Kind: harness.EventThinking, Detail: map[string]any{"text": "the key is " + key}})
	if err != nil || kept.Detail["text"] != "the key is "+masked {
		t.Fatalf("thinking = %v, %v; want its text masked", kept, err)
	}
	if string(r.Transcript()) != got {
		t.Fatalf("thinking reached the record:\n%s", r.Transcript())
	}
}
