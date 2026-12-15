package intake_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// refusalSandboxRule is the sandbox rule every reproduction refusal names.
const refusalSandboxRule = "the sandbox has one checkout, the command runs in place"

// A reproduction command that chains cd or creates a git worktree is
// refused with a reason naming the sandbox rule; a plain command, or a cd
// the command undoes itself, passes.
func TestValidateReproCommandRefusesACdOrAWorktree(t *testing.T) {
	for _, tc := range []struct {
		cmd    string
		refuse bool
	}{
		{"", false},
		{"make repro", false},
		{"go test ./...", false},
		{"git status && make test", false},
		{"echo cd to a directory", false},
		{"cd /tmp/x && make repro", true},
		{"make repro && cd other", true},
		{"make a; cd b; make c", true},
		{"cd /tmp/x || make repro", true},
		{"make repro\ncd dir\nmake b", true},
		{"cd x && cmd && cd -", false},
		{"cd /tmp/x && make repro && cd -", false},
		{"cd a && cmd && cd - && cd b && make c && cd -", false},
		{"cd x && cmd && cd - && cd y", true},
		{"cd a && cmd && cd - && cd b && make c", true},
		{"cd x && cmd && cd ..", true},
		{"cd - && cd x && cmd && cd -", true},
		{"cd x && cmd && cd - && cd -", true},
		{"cd - && make repro", true},
		{"git worktree add /tmp/w HEAD", true},
		{"make repro && GIT=1 git worktree list", true},
		{"CDIR=/tmp/x cd-helper", false},
	} {
		reason := factoryd.ValidateReproCommand(tc.cmd)
		if (reason != "") != tc.refuse {
			t.Errorf("ValidateReproCommand(%q) = %q, refusal wanted %v", tc.cmd, reason, tc.refuse)
		}
		if reason != "" && !strings.Contains(reason, refusalSandboxRule) {
			t.Errorf("ValidateReproCommand(%q) = %q, refusal does not name the sandbox rule %q", tc.cmd, reason, refusalSandboxRule)
		}
	}
}

// A writer's agent issue whose directories all sit under a workflow
// directory, in any case, is a person's card: the push rule keeps agents
// out of them. One path outside, a path that only looks like one, or no
// directories leave it an agent's card.
func TestAnIssueOnWorkflowDirectoriesOnlyIsAPersonsCard(t *testing.T) {
	r := newRig(t, "refusal")
	for _, tc := range []struct {
		dirs string
		kind string
	}{
		{".forgejo/workflows/pr.yml", "human"},
		{"./.github, .Gitea/y.yml", "human"},
		{".forgejo/x, internal/x.go", "agent"},
		{"/.forgejo/x", "agent"},
		{".forgejo-helper/x", "agent"},
		{"", "agent"},
	} {
		body := "Change the pipeline."
		if tc.dirs != "" {
			body += refusalBlock("directories: " + tc.dirs)
		}
		n := r.fj.AddIssue(codeRepo, writer, "Change the pipeline", body, "agent").Number
		if rec := r.post("issues", issuePayload("opened", n, writer, "Change the pipeline", body, "agent")); rec.Code != http.StatusOK {
			t.Fatalf("%q: webhook %d %s", tc.dirs, rec.Code, rec.Body)
		}
		c, ok, err := r.pg.TaskByIssue(context.Background(), codeRepo, n)
		if err != nil || !ok || c.Kind != tc.kind {
			t.Errorf("%q: card %+v %v %v, want a %s card", tc.dirs, c.Kind, ok, err, tc.kind)
		}
		if started := slices.Contains(r.wf.Started(), c.ID); started != (tc.kind == "agent") {
			t.Errorf("%q: workflow started %v, want %v", tc.dirs, started, tc.kind == "agent")
		}
	}
}
