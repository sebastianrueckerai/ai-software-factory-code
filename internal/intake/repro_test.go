//go:build intake_refusal

package intake_test

import (
	"context"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// refusalSandboxRule is the sandbox rule every reproduction refusal names.
const refusalSandboxRule = "the sandbox has one checkout, the command runs in place"

func TestReproCommandIsTheFirstReproBlock(t *testing.T) {
	for body, want := range map[string]string{
		"":         "",
		"no block": "",
		"Fix it.\n\n```repro\ngo test ./x\n```\n":             "go test ./x",
		"```sh\nls\n```\n```repro\r\nmake a\r\nmake b\r\n```": "make a\nmake b",
		"```repro\nnever closed":                              "",
		"```repro\n```":                                       "",
		"```reproduce\nx\n```":                                "",
		"  ```repro  \n  cmd\n  ```  ":                        "cmd",
	} {
		if got := factoryd.ReproCommand(body); got != want {
			t.Errorf("ReproCommand(%q) = %q, want %q", body, got, want)
		}
	}
}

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

// The person's card of a refused reproduction command says what to do,
// names the issue, the poster and the sandbox rule its command breaks; an
// issue title that would pass a why's length is left out of it.
func TestReproQuestionNamesTheIssueThePosterAndTheRule(t *testing.T) {
	closeDone, ok1 := factoryd.ChoiceOf(factoryd.ActClose + "/done")
	park, ok2 := factoryd.ChoiceOf(factoryd.KeyPark)
	if !ok1 || !ok2 {
		t.Fatal("the vocabulary lacks close/done or park")
	}
	q := factoryd.ReproQuestion("Gateway: the 429 retry loses the request id", "sebastian", factoryd.ValidateReproCommand("cd /tmp/x && make repro"))
	want := factoryd.HumanQuestion{Ask: "Write the reproduction command so the sandbox can run it, then file the issue again",
		Why:      "The reproduction command sebastian wrote for “Gateway: the 429 retry loses the request id” breaks the sandbox rule, so no agent works on the issue",
		Happened: "The command runs cd out of the checked-out worktree: the sandbox has one checkout, the command runs in place.",
		Choices:  []factoryd.QuestionChoice{closeDone, park}}
	if !reflect.DeepEqual(q, want) {
		t.Errorf("ReproQuestion = %+v, want %+v", q, want)
	}
	if q := factoryd.ReproQuestion("A card", "sebastian", factoryd.ValidateReproCommand("git worktree add /tmp/w HEAD")); q.Happened != "The command creates a git worktree: "+refusalSandboxRule+"." {
		t.Errorf("worktree Happened = %q, want the sandbox rule named", q.Happened)
	}
	for _, title := range []string{strings.Repeat("The gateway drops the request id ", 3), "Gateway — the retry loses the request id",
		"Gateway; the retry loses the request id", "The retry fails. It loses the request id"} {
		if q := factoryd.ReproQuestion(title, "sebastian", factoryd.ValidateReproCommand("cd /tmp/x && make repro")); q.Why != "The reproduction command sebastian wrote breaks the sandbox rule, so no agent works on the issue" {
			t.Errorf("the why of title %q = %q, want the why without it, which a face shows", title, q.Why)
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
