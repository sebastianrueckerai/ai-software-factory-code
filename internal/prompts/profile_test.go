package prompts

import (
	"strings"
	"testing"
	"testing/fstest"
)

// testWriting is a guide G and the forms line and chat, L and H.
var testWriting = writing{Form: func(name string) (string, bool) {
	text, ok := map[string]string{"line": "L", "chat": "H"}[name]
	return text, ok
}}

const validProfile = `step: x
purpose: review
reader: human
forms: [line]
chunks: [c]
paragraph: p
facts: x
answer: ""
tools:
  builtin: []
  gateway: []
  chat: []
agents_md: false
budget_words: 10
`

func profileFS(profile string) fstest.MapFS {
	return fstest.MapFS{
		"profiles/x.yaml": {Data: []byte(profile)},
		"chunks/c.md":     {Data: []byte("C\n")},
		"steps/p.md":      {Data: []byte("P\n")},
	}
}

func TestProfilesDecodeStrictly(t *testing.T) {
	_, err := load(profileFS(validProfile+"tool_policy: x\n"), testWriting)
	if err == nil || !strings.Contains(err.Error(), "field tool_policy not found") {
		t.Fatalf("load = %v, want the unknown key refused", err)
	}
}

func TestProfileRules(t *testing.T) {
	if _, err := load(profileFS(validProfile), testWriting); err != nil {
		t.Fatalf("the valid profile: %v", err)
	}
	for name, row := range map[string]struct{ from, to, want string }{
		"no purpose":                {"purpose: review", "purpose: \"\"", `step x: purpose "" is neither a policy purpose nor session`},
		"unknown purpose":           {"purpose: review", "purpose: sell", `step x: purpose "sell" is neither a policy purpose nor session`},
		"no reader":                 {"reader: human", "reader: \"\"", `step x: reader "", want human, model or code`},
		"no facts":                  {"facts: x", "facts: \"\"", "step x: facts names no renderer"},
		"no budget":                 {"budget_words: 10", "budget_words: 0", "step x: budget_words is 0, want the most words its fixture prompt holds"},
		"model with forms":          {"reader: human", "reader: model", "step x: reader model carries forms"},
		"code with forms":           {"reader: human", "reader: code", "step x: reader code carries forms"},
		"unknown form":              {"forms: [line]", "forms: [poem]", `step x: form "poem" is no form`},
		"unknown chunk":             {"chunks: [c]", "chunks: [d]", `step x: chunk "d" has no file chunks/d.md`},
		"unknown paragraph":         {"paragraph: p", "paragraph: q", `step x: paragraph "q" has no file steps/q.md`},
		"form twice":                {"forms: [line]", "forms: [line, chat, line]", `step x: forms name "line" twice`},
		"chunk twice":               {"chunks: [c]", "chunks: [c, c]", `step x: chunks name "c" twice`},
		"builtin twice":             {"builtin: []", "builtin: [read, read]", `step x: tools.builtin name "read" twice`},
		"gateway twice":             {"builtin: []\n  gateway: []", "builtin: [read]\n  gateway: [digest, digest]", `step x: tools.gateway name "digest" twice`},
		"chat twice":                {"chat: []", "chat: [board, board]", `step x: tools.chat name "board" twice`},
		"unknown builtin":           {"builtin: []", "builtin: [patch]", `step x: builtin tool "patch" is not one of [bash check edit glob grep outline read todowrite uses]`},
		"an always denied builtin":  {"builtin: []", "builtin: [task]", `step x: builtin tool "task" is not one of [bash check edit glob grep outline read todowrite uses]`},
		"unknown gateway":           {"builtin: []\n  gateway: []", "builtin: [read]\n  gateway: [teleport]", `step x: gateway tool "teleport" is not a policy tool`},
		"gateway with no harness":   {"gateway: []", "gateway: [digest]", "step x: tools.gateway needs tools.builtin: only a harness session calls the gateway's tools"},
		"agents_md with no harness": {"agents_md: false", "agents_md: true", "step x: agents_md needs tools.builtin: only the harness loads AGENTS.md"},
		"chat in a harness":         {"builtin: []\n  gateway: []\n  chat: []", "builtin: [read]\n  gateway: []\n  chat: [board]", "step x: tools.chat with tools.builtin: a harness session has no chat tools"},
		"unknown chat tool":         {"chat: []", "chat: [teleport]", `step x: chat tool "teleport" is not one of policy.ChatTools`},
		"a tool in two tiers":       {"chat: []", "chat: [card]\n  rare: [card]", `step x: chat tool "card" is in tools.chat and tools.rare`},
		"rare with no core":         {"chat: []", "chat: []\n  rare: [board]", "step x: tools.rare and tools.attached need tools.chat and no tools.builtin: they are the console chat's tiers"},
		"chat with no tool budget":  {"chat: []", "chat: [card]", "step x: budget_tool_words is 0 with 1 chat tools, want the most words its chat tools hold, and 0 without chat tools"},
		"size not a size":           {"budget_words: 10", "budget_words: 10\nsize: large", `step x: size "large", want small or none (the default size)`},
		"size with no harness":      {"budget_words: 10", "budget_words: 10\nsize: small", "step x: size needs tools.builtin: only a harness session has a pod"},
		"a tool budget, no chat":    {"budget_words: 10", "budget_words: 10\nbudget_tool_words: 5", "step x: budget_tool_words is 5 with 0 chat tools, want the most words its chat tools hold, and 0 without chat tools"},
	} {
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(validProfile, row.from) {
				t.Fatalf("the valid profile lacks %q", row.from)
			}
			_, err := load(profileFS(strings.Replace(validProfile, row.from, row.to, 1)), testWriting)
			if err == nil || err.Error() != row.want {
				t.Errorf("load = %v, want %s", err, row.want)
			}
		})
	}
}

func TestStepNameIsTheFileName(t *testing.T) {
	fsys := profileFS(strings.Replace(validProfile, "step: x", "step: b", 1))
	fsys["profiles/a.yaml"] = fsys["profiles/x.yaml"]
	delete(fsys, "profiles/x.yaml")
	_, err := load(fsys, testWriting)
	if want := "profiles/a.yaml: step b, want a"; err == nil || err.Error() != want {
		t.Errorf("load = %v, want %s", err, want)
	}
}

func TestSmallSessionsAreThePlannerStepsTheMapAndScreening(t *testing.T) {
	for step, want := range map[string]bool{
		"planner-spec": true, "planner-criteria": true, "planner-cards": true, "planner-replan": true, "planner-revert": true,
		"repo-map": true, "screening": true, "coding": false, "coding-card": false, "prover": false, "no-such-step": false,
	} {
		if got := SmallSession(step); got != want {
			t.Errorf("SmallSession(%s) = %v, want %v", step, got, want)
		}
	}
}
