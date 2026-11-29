package factoryd

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

// newContextSeed is one card on the test store: a person's coding card
// with a session and its timeline, an object store and a chat store the
// export reads.
func newContextSeed(t *testing.T, objective string) *FixtureExporter {
	t.Helper()
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "ctxexport"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks, events, chat_conversations, chat_messages CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	objects := &fakeObjectStore{}
	tl := []byte(`{"step":"session_start","session":"s1","attempt":1}
{"step":"checkin","decision":"message","detector":"repetition","trip":"60 tool calls without a file change","guidance":"Run bash check changed before you end the session.","record":{"moment":"session","session":"s1","parent_session":"s1","decision":"continue"}}
`)
	objects.puts = append(objects.puts, struct {
		key  string
		body []byte
	}{"sessions/t-ctx/timeline.jsonl", tl})
	objects.puts = append(objects.puts, struct {
		key  string
		body []byte
	}{"sessions/t-ctx/s1.jsonl", []byte("2026-11-12T22:00:00Z agent message: the fix is half done\n")})
	if err := s.CreateTask(ctx, Task{ID: "t-ctx", Kind: "agent", BudgetEUR: 5, Status: "running", Repository: "sf/r",
		IssueNumber: 1777, Track: "direct", Source: "webhook", Author: "poster", CreatedAt: fixtureStart, Objective: objective}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	return &FixtureExporter{Store: s, Chat: s, Objects: objects, Scrub: redact.New(),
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

// The walk scrubs the values of a map field, not only the fields of a
// struct and the rows of a slice: a map that joins the fixture tree cannot
// carry a token or an email out.
func TestScrubContextScrubsMapValues(t *testing.T) {
	type withMap struct {
		Notes map[string]string `json:"notes"`
	}
	v := withMap{Notes: map[string]string{
		"owner": "reach me at dev@womb.example, key ghp_" + strings.Repeat("a1", 16) + ".",
	}}
	ex := &FixtureExporter{Scrub: redact.New()}
	if err := ex.scrubValue(reflect.ValueOf(&v).Elem(), "$", []string{"womb.example"}); err != nil {
		t.Fatalf("scrub: %v", err)
	}
	if got := v.Notes["owner"]; got != "reach me at human@example.invalid, key [redacted]." {
		t.Errorf("notes[owner] = %q, want the email masked and the token scrubbed", got)
	}
}

// contextPolicy is the export's fixture policy: one project, the coder
// class's defaults.
func contextPolicy() policy.Tree {
	return policy.Tree{Projects: map[string]policy.ProjectConfig{
		"app": {Repository: "sf/r", Autonomy: policy.AutonomyAutonomous, MergeRule: policy.MergeHuman}},
		Document: policy.Document{Version: 1, Classes: map[string]policy.Class{"coder": {Session: "code"}}}}
}
