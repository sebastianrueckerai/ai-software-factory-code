package projects_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

func TestANewProjectsFileIsJudgedWithTheTreeAtInfrasHeadAndAKnownNameIsRefused(t *testing.T) {
	files := policyFixture(t)
	ladder := policyLadder()
	linkshort := files["projects/linkshort.yaml"]
	delete(files, "projects/linkshort.yaml")
	if err := factoryd.CheckProjectFile(files, "linkshort", linkshort, ladder); err != nil {
		t.Fatalf("the exit test's file: %v", err)
	}
	if _, ok := files["projects/linkshort.yaml"]; ok {
		t.Error("CheckProjectFile added the file to the caller's map")
	}
	bad := []byte(strings.Replace(string(linkshort), "process: spec", "process: specs", 1))
	err := factoryd.CheckProjectFile(files, "linkshort", bad, ladder)
	if want := `projects/linkshort.yaml: process "specs": no file processes/specs.yaml (processes: maintenance, spec)`; err == nil || err.Error() != want {
		t.Errorf("unknown process: %v, want %s", err, want)
	}
	err = factoryd.CheckProjectFile(files, "demo-app", linkshort, ladder)
	if want := "projects/demo-app.yaml: the file exists at infra's head: the project is there already"; err == nil || err.Error() != want {
		t.Errorf("existing name: %v, want %s", err, want)
	}
}
