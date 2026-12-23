package policy_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The default classes count a command as a check only when the whole
// command is a run of the check script, so a command that rides along with
// one (a sleep before it) is no check.
func TestDefaultCommandClassesMatchOnlyWholeCheckCommands(t *testing.T) {
	classOf := policy.ProjectConfig{}.CommandClassOf()
	for command, want := range map[string]string{
		"bash check":     "check",
		"bash ./check":   "check",
		"./check":        "check",
		"  bash check  ": "check",
		"bash check test ./internal/console TestX":    "check",
		"CHECK_REPORT=$TMPDIR/c1.xml bash check test": "check",
		"bash check 2>&1 | tail -n 40":                "check",
		"bash check changed":                          "check_changed",
		"./check changed 2>&1":                        "check_changed",
		"cd web && bash check":                        "check",
		"cd web && bash check changed":                "check_changed",
		"x; bash check":                               "",
		"sleep 600; bash check":                       "",
		"bash check; sleep 600":                       "",
		"bash check && sleep 600":                     "",
		"bash check | sleep 600":                      "",
		"bash check $(sleep 600)":                     "",
		"cd x; sleep 600 && bash check":               "",
		"FOO=1;sleep 600; bash check":                 "",
		"bash check; rm -rf x":                        "",
		"bash check | tee out.txt":                    "",
		"bash check 2>&1 | tail -n 40; sleep 600":     "",
		"X=$(sleep 600) bash check":                   "",
		"X=`sleep 600` bash check":                    "",
		"bash check\nsleep 600":                       "",
		"bash check test\nsleep 600":                  "",
		"bash checkout":                               "",
		"echo bash check":                             "",
		"go test ./...":                               "",
	} {
		if got := classOf(command); got != want {
			t.Errorf("%q is class %q, want %q", command, got, want)
		}
	}
}
