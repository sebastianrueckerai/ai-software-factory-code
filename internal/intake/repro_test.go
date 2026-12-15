package intake_test

import (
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
