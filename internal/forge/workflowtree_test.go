package forge_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
)

// The rule program in .forgejo/layers is no part of the workflow
// directory's entries: a commit that changes it keeps them, and a commit
// that changes a workflow beside it does not.
func TestTheWorkflowEntriesLeaveOutTheRuleProgram(t *testing.T) {
	f := forgetest.New(t)
	f.AddRepo("factory-agent/r", map[string]string{".forgejo/workflows/pr.yml": "on: push\n", ".forgejo/layers/main.go": "package main\n", "README.md": "# r\n"})
	c := &forge.Forgejo{BaseURL: f.URL, BotUser: f.BotUser, BotPassword: f.BotPassword}
	entries := func(commit string) string {
		t.Helper()
		m, err := c.WorkflowTreeEntries(t.Context(), "factory-agent", "r", commit)
		if err != nil {
			t.Fatal(err)
		}
		return m[".forgejo"]
	}
	base := entries(f.Branch("factory-agent/r", "main"))
	if base == "" {
		t.Fatal("no entries for .forgejo")
	}
	program := f.Commit("factory-agent/r", "program", "a rule", map[string]string{".forgejo/layers/main.go": "package main\n\nfunc main() {}\n"})
	if got := entries(program); got != base {
		t.Errorf("a change of the program: entries\n%s\nwant\n%s", got, base)
	}
	workflow := f.Commit("factory-agent/r", "workflow", "evil", map[string]string{".forgejo/workflows/pr.yml": "on: push\n  - evil\n"})
	if got := entries(workflow); got == base {
		t.Errorf("a change of a workflow kept the entries\n%s", got)
	}
	file := f.Commit("factory-agent/r", "file", "beside", map[string]string{".forgejo/layersx": "x\n"})
	if got := entries(file); got == base {
		t.Errorf("a file beside the program kept the entries\n%s", got)
	}
}
