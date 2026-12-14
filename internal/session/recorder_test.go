package session_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
)

// recordPuts is every body a session's history key was put with, in order.
func recordPuts(t *testing.T, store *objectstest.Store, key string) [][]byte {
	t.Helper()
	var out [][]byte
	for _, r := range store.Requests() {
		if r.Method == "PUT" && r.Key == key {
			out = append(out, r.Body)
		}
	}
	if len(out) == 0 {
		t.Fatalf("no record was put under %s", key)
	}
	return out
}

// A session's history is one JSONL object under sessions/<task-id>/,
// re-put whole on every event: every earlier put is a prefix of the final
// object, so a killed session leaves its partial history readable, and its
// row names its card, its parent and its model alias.
func TestARecorderStreamsItsHistoryToTheObjectStore(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "fix it", Repository: repo, SHA: "abc123", BudgetEUR: 2, Track: "direct"})
	r, err := factoryd.NewSessionRecorder(ctx, w.pg.PGStore, w.s3, redact.New(), "t1", "s1", "s0", "factory/small")
	if err != nil {
		t.Fatalf("NewSessionRecorder: %v", err)
	}
	if got := r.Transcript(); len(got) != 0 {
		t.Fatalf("a fresh recorder's transcript = %q, want nothing", got)
	}
	events := []harness.Event{
		{Time: time.Unix(1000, 0).UTC(), Kind: harness.EventCheckpoint},
		{Time: time.Unix(1001, 0).UTC(), Kind: harness.EventCommand, Detail: map[string]any{"command": "go test ./...", "exit": 0}},
		{Time: time.Unix(1002, 0).UTC(), Kind: harness.EventModelCall, Detail: map[string]any{"cost": 0.00021}},
	}
	for _, ev := range events {
		if _, err := r.Record(ctx, ev); err != nil {
			t.Fatalf("Record: %v", err)
		}
	}
	puts := recordPuts(t, w.store, "sessions/t1/s1.jsonl")
	final := string(puts[len(puts)-1])
	lines := strings.Split(strings.TrimSuffix(final, "\n"), "\n")
	if len(lines) != len(events) {
		t.Fatalf("final object has %d lines, want %d: %q", len(lines), len(events), final)
	}
	for i, line := range lines {
		var got harness.Event
		if err := json.Unmarshal([]byte(line), &got); err != nil {
			t.Fatalf("line %d is not an event: %v (%q)", i, err, line)
		}
		if got.Kind != events[i].Kind || !got.Time.Equal(events[i].Time) {
			t.Fatalf("line %d = %+v, want %+v", i, got, events[i])
		}
	}
	for i, p := range puts {
		if !strings.HasPrefix(final, string(p)) {
			t.Fatalf("PUT %d is not a prefix of the final object", i)
		}
	}
	sess, ok, err := w.pg.Session(ctx, "s1")
	if err != nil || !ok {
		t.Fatalf("Session = (%v, %v)", ok, err)
	}
	if sess.TaskID != "t1" || sess.ParentSessionID != "s0" {
		t.Fatalf("session row = %+v", sess)
	}
	if task, ok, _ := w.pg.Task(ctx, "t1"); !ok || task.ModelAlias != "small" {
		t.Fatalf("task = %+v, want its model alias small", task)
	}
}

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

// Transcript is the live session's record for the in-session check-in:
// the history so far, whole, as a copy the caller cannot corrupt.
func TestTheTranscriptIsTheHistoryAsACopy(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.store.Put("sessions/t1/s1.jsonl", []byte("kept\n"))
	r, err := factoryd.ResumeSessionRecorder(ctx, w.pg.PGStore, w.s3, redact.New(), "t1", "s1")
	if err != nil {
		t.Fatalf("ResumeSessionRecorder: %v", err)
	}
	kept, _ := w.store.Object("sessions/t1/s1.jsonl")
	if got := r.Transcript(); string(got) != string(kept) {
		t.Fatalf("a resumed recorder's transcript = %q, want the object it resumed", got)
	}
	ev := harness.Event{Time: time.Unix(1000, 0).UTC(), Kind: harness.EventCheckpoint, Detail: map[string]any{"diff": map[string]any{"files": 1}}}
	if _, err := r.Record(ctx, ev); err != nil {
		t.Fatal(err)
	}
	want, _ := w.store.Object("sessions/t1/s1.jsonl")
	if got := r.Transcript(); !strings.HasPrefix(string(got), string(kept)) || !strings.Contains(string(got), `"checkpoint"`) {
		t.Fatalf("transcript = %q, want the history as it was put", got)
	}
	got := r.Transcript()
	got[0] = 'X'
	if again := r.Transcript(); string(again) != string(want) {
		t.Fatalf("a mutated transcript reached the history: %q", again)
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

// The scrub keeps what the record is read for: a command that names a long
// test, a path with capitals and a long identifier in a todo stay as
// written; a digest under a sha256 key stays; and every value type passes,
// numbers, bools and nulls as they were.
func TestTheScrubKeepsIdentifiersAndEveryValueType(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	r, err := factoryd.NewSessionRecorder(ctx, w.pg.PGStore, w.s3, redact.New(), "t1", "s1", "", "factory/small")
	if err != nil {
		t.Fatal(err)
	}
	key := "sk-abcdefghijklmnop1234"
	command := "go test ./internal/factoryd/ -run TestWorkingStateCutsOnRuneBoundaries -count=1"
	path := "/workspace/repo/web/src/components/ProjectBoardDrawer.tsx"
	todo := "name it TestSizeTripSeesACheckpointQueuedBehindAnAnswer"
	ev := harness.Event{Kind: harness.EventSupervisor, Detail: map[string]any{
		"record": &factoryd.CheckInRecord{Model: "big", Reason: "found " + key},
		"lines":  []string{"a", "key " + key},
		"nested": []any{[]any{"key " + key, 7}},
		"count":  int64(9007199254740993), "cost": 0.00021, "called": true, "none": nil,
		"command": command, "path": path,
		"args": map[string]any{"todos": []any{map[string]any{"status": "pending", "content": todo}}},
	}}
	if _, err := r.Record(ctx, ev); err != nil {
		t.Fatal(err)
	}
	got := string(r.Transcript())
	if strings.Contains(got, key) {
		t.Fatalf("a key shape reached the record: %s", got)
	}
	for _, want := range []string{`"model":"big"`, `"reason":"found [redacted]"`, `"lines":["a","key [redacted]"]`, `"nested":[["key [redacted]",7]]`,
		`"count":9007199254740993`, `"cost":0.00021`, `"called":true`, `"none":null`,
		`"command":"` + command + `"`, `"path":"` + path + `"`, `"content":"` + todo + `"`} {
		if !strings.Contains(got, want) {
			t.Errorf("record lacks %s:\n%s", want, got)
		}
	}
}
