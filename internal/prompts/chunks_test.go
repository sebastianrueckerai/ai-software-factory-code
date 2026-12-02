package prompts

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// countWords matches build.go's word count for the standing text.
func countWords(t string) int {
	n := 0
	for _, w := range strings.Fields(t) {
		if strings.TrimSpace(w) != "" {
			n++
		}
	}
	return n
}

func chunk(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("chunks", name+".md"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The factory chunk orients a step and defines card, brief, planner and
// session in 89 words, under 90.
func TestFactoryChunk(t *testing.T) {
	if got := countWords(chunk(t, "factory")); got > 90 {
		t.Errorf("the factory chunk holds %d words, over 90", got)
	}
}

// The narration chunk is the approved caveman text, 72 words.
func TestNarrationChunk(t *testing.T) {
	if got := countWords(chunk(t, "narration")); got != 72 {
		t.Errorf("the narration chunk holds %d words, want 72", got)
	}
	if !strings.Contains(chunk(t, "narration"), "like a smart caveman") {
		t.Errorf("the narration chunk is not the caveman text")
	}
}

// The coding guide chunk is the approved two paragraphs: 292 words, the
// guide first and the test rules second.
func TestCodingGuideChunk(t *testing.T) {
	s := chunk(t, "coding-guide")
	if got := countWords(s); got != 292 {
		t.Errorf("the coding guide chunk holds %d words, want 292", got)
	}
	if !strings.Contains(s, "Coding guide: Read the task") {
		t.Errorf("the coding guide chunk misses its label-colon opening")
	}
	if i := strings.Index(s, "Tests. Write the test before the change"); i < 0 {
		t.Errorf("the coding guide chunk misses its test-writing paragraph")
	} else if strings.Index(s, "Comments only for what the code cannot say") > i {
		t.Errorf("the test paragraph must follow the guide paragraph")
	}
}

// A chunk is simple text: no em dash, no en dash, no semicolon.
func TestChunksAreSimpleText(t *testing.T) {
	for _, name := range []string{"factory", "narration", "coding-guide"} {
		s := chunk(t, name)
		if strings.ContainsAny(s, "—–;") {
			t.Errorf("the %s chunk holds an em dash, an en dash or a semicolon", name)
		}
	}
}

// narration is listed by exactly the profiles with a non-empty
// tools.builtin, and by the five direct steps that write between tool
// calls. The project agent carries none: a human reads every turn.
func TestNarrationCarriers(t *testing.T) {
	entries, err := filepath.Glob("profiles/*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	direct := []string{"checkin-session", "checkin-dead", "checkin-gate", "case-checkin", "research"}
	for _, e := range entries {
		b, err := os.ReadFile(e)
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		name := filepath.Base(e)
		hasTools := strings.Contains(s, "builtin: [") && !strings.Contains(s, "builtin: []")
		hasNarr := slices.Contains(chunkList(s), "narration")
		isDirect := slices.Contains(direct, strings.TrimSuffix(name, ".yaml"))
		if hasNarr != (hasTools || isDirect) {
			t.Errorf("%s: narration = %t, want %t (builtin tools %t, direct step %t)", name, hasNarr, hasTools || isDirect, hasTools, isDirect)
		}
	}
	if slices.Contains(chunkList(mustRead(t, "profiles/project-agent.yaml")), "narration") {
		t.Errorf("the project agent carries narration, and a human reads every turn")
	}
}

func chunkList(profile string) []string {
	i := strings.Index(profile, "chunks: [")
	if i < 0 {
		return nil
	}
	j := strings.Index(profile[i:], "]")
	inner := profile[i+len("chunks: [") : i+j]
	var out []string
	for _, p := range strings.Split(inner, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// The attacks chunk rides the two screening steps, and no other profile
// names it: the attack list is the outsiders' judging, nothing else's.
func TestAttacksChunkCarriers(t *testing.T) {
	entries, err := filepath.Glob("profiles/*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		s := string(mustRead(t, e))
		name := strings.TrimSuffix(filepath.Base(e), ".yaml")
		hasAttacks := slices.Contains(chunkList(s), "attacks")
		if hasAttacks != (name == "screening" || name == "answer-screener") {
			t.Errorf("%s: attacks = %t, want %t", name, hasAttacks, name == "screening" || name == "answer-screener")
		}
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
