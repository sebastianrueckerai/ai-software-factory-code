package session_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
)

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
