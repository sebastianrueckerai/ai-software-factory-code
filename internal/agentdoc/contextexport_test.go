package agentdoc_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
)

// newContextSeed is one card on the test store: a person's coding card
// with a session and its timeline, an object store and a chat store the
// export reads.
func newContextSeed(t *testing.T, objective string) *factoryd.FixtureExporter {
	t.Helper()
	ctx := context.Background()
	s := pgStore(t, "ctxexport", `TRUNCATE tasks, events, chat_conversations, chat_messages CASCADE`)
	objects, _ := objectStore(t)
	tl := []byte(`{"step":"session_start","session":"s1","attempt":1}
{"step":"checkin","decision":"message","detector":"repetition","trip":"60 tool calls without a file change","guidance":"Run bash check changed before you end the session.","record":{"moment":"session","session":"s1","parent_session":"s1","decision":"continue"}}
`)
	for key, body := range map[string][]byte{
		"sessions/t-ctx/timeline.jsonl": tl,
		"sessions/t-ctx/s1.jsonl":       []byte("2026-11-12T22:00:00Z agent message: the fix is half done\n"),
	} {
		if err := objects.Put(ctx, key, body); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CreateTask(ctx, kernel.Task{ID: "t-ctx", Kind: "agent", BudgetEUR: 5, Status: "running", Repository: "sf/r",
		IssueNumber: 1777, Track: "direct", Source: "webhook", Author: "poster", CreatedAt: fixtureAt(0), Objective: objective}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	return &factoryd.FixtureExporter{Store: s, Chat: s, Objects: objects, Scrub: redact.New(),
		Policy: contextPolicy(), Now: func() time.Time { return fixtureAt(60) }}
}

// The export keeps the card's words and scrubs the token in them: an
// objective holding a 36-character ghp_ token exports its words and the
// scrubber's mask.
func TestExportContextScrubsTokens(t *testing.T) {
	ex := newContextSeed(t, "Fix the counter\n\nFix X and only X, key ghp_"+strings.Repeat("a1", 16)+".")
	f, err := ex.ExportContext(context.Background(), "sf/r", 1777)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if got := f.Brief.Text.Body; got != "Fix X and only X, key [redacted]." {
		t.Errorf("brief.Text.Body = %q, want the words with the scrubber's mask", got)
	}
	if f.CheckIn == nil || f.CheckIn.Guidance != "Run bash check changed before you end the session." {
		t.Errorf("the check-in's guidance = %+v, want the timeline's", f.CheckIn)
	}
	if f.CheckIn.Tail != "2026-11-12T22:00:00Z agent message: the fix is half done\n" {
		t.Errorf("the check-in's tail = %q, want the session record's", f.CheckIn.Tail)
	}
}

// An email the mask does not know refuses the export, naming the JSON
// path it sits at.
func TestExportContextRefusesAnUnknownEmail(t *testing.T) {
	ex := newContextSeed(t, "Fix the counter\n\nFix X, wrote about it as someone@example.org.")
	_, err := ex.ExportContext(context.Background(), "sf/r", 1777)
	if err == nil || !strings.Contains(err.Error(), "$.brief.Text.Body") {
		t.Fatalf("an email in the brief refuses with its JSON path, got %v", err)
	}
}

// contextPolicy is the export's fixture policy: one project, the coder
// class's defaults.
func contextPolicy() policy.Tree {
	return policy.Tree{Projects: map[string]policy.ProjectConfig{
		"app": {Repository: "sf/r", Autonomy: policy.AutonomyAutonomous, MergeRule: policy.MergeHuman}},
		Document: policy.Document{Version: 1, Classes: map[string]policy.Class{"coder": {Session: "code"}}}}
}

// An email of a login or a domain the mask knows becomes the stand-in, and the export goes on.
func TestExportContextMasksAKnownEmail(t *testing.T) {
	ex := newContextSeed(t, "Fix the counter\n\nFix X, wrote to dev@womb.example and to poster@mail.example.")
	ex.Mask = []string{"womb.example", "poster"}
	f, err := ex.ExportContext(context.Background(), "sf/r", 1777)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if got, want := f.Brief.Text.Body, "Fix X, wrote to human@example.invalid and to human@example.invalid."; got != want {
		t.Errorf("brief.Text.Body = %q, want %q", got, want)
	}
}
