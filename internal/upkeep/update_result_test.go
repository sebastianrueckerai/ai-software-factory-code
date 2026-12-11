package upkeep_test

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"go.temporal.io/sdk/temporal"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

const updateUnitKeys = ". It prints one JSON object per line with the keys name, from and to, and at will packages"

// A result outside its shape is refused for good, with what the command
// must change.
func TestUpdateRefusesAResultOutsideItsShapeForGood(t *testing.T) {
	for name, tc := range map[string]struct {
		files, links map[string]string
		want         string
	}{
		"a workflow file": {map[string]string{"changed": ".forgejo/workflows/pr.yml\x00", "files/.forgejo/workflows/pr.yml": "on: push\n"}, nil,
			"the update changed .forgejo/workflows/pr.yml under .forgejo/, which no update changes: the apply command leaves .forgejo/ as it is"},
		"a gitea workflow": {map[string]string{"changed": ".gitea/workflows/pr.yml\x00", "files/.gitea/workflows/pr.yml": "x"}, nil,
			"the update changed .gitea/workflows/pr.yml under .gitea/, which no update changes: the apply command leaves .gitea/ as it is"},
		"a github workflow": {map[string]string{"gone": ".github/workflows/pr.yml\x00"}, nil,
			"the update changed .github/workflows/pr.yml under .github/, which no update changes: the apply command leaves .github/ as it is"},
		"a path outside": {map[string]string{"gone": "../x\x00"}, nil, `the update changed "../x", which is no path inside the repository`},
		"an absolute":    {map[string]string{"changed": "/etc/passwd\x00"}, nil, `the update changed "/etc/passwd", which is no path inside the repository`},
		"an unclean":     {map[string]string{"changed": "a/../b\x00"}, nil, `the update changed "a/../b", which is no path inside the repository`},
		"git's own":      {map[string]string{"changed": ".git/config\x00", "files/.git/config": "x"}, nil, `the update changed ".git/config", which is no path inside the repository`},
		"a symlink":      {map[string]string{"changed": "a\x00"}, map[string]string{"files/a": "/etc/passwd"}, "the update changed a, which is no regular file: an update writes files alone"},
		"a lost copy":    {map[string]string{"changed": "a\x00"}, nil, "the update pod's result names a and holds no copy of it"},
		"no JSON": {map[string]string{"units": "react 19.1.0 19.2.0\n"}, nil,
			`the list command printed "react 19.1.0 19.2.0", which is no unit: invalid character 'r' looking for beginning of value` + updateUnitKeys},
		"another key": {map[string]string{"units": `{"name":"a","from":"1","to":"2","why":"x"}` + "\n"}, nil,
			`the list command printed "{\"name\":\"a\",\"from\":\"1\",\"to\":\"2\",\"why\":\"x\"}", which is no unit: json: unknown field "why"` + updateUnitKeys},
		"no to": {map[string]string{"units": `{"name":"a","from":"1"}` + "\n"}, nil,
			`the list command printed "{\"name\":\"a\",\"from\":\"1\"}", which is no unit: its to is 1 to 200 characters with no control character` + updateUnitKeys},
		"a control character": {map[string]string{"units": `{"name":"a\u0007","from":"1","to":"2"}` + "\n"}, nil,
			`the list command printed "{\"name\":\"a\\u0007\",\"from\":\"1\",\"to\":\"2\"}", which is no unit: its name is 1 to 200 characters with no control character` + updateUnitKeys},
		"a package without its ecosystem": {map[string]string{"units": `{"name":"a","from":"1","to":"2","packages":[{"name":"x"}]}` + "\n"}, nil,
			`the list command printed "{\"name\":\"a\",\"from\":\"1\",\"to\":\"2\",\"packages\":[{\"name\":\"x\"}]}", which is no unit: its package 1 is an object with the strings ecosystem and name, each 1 to 200 characters with no control character` + updateUnitKeys},
		"a name twice": {map[string]string{"units": `{"name":"a","from":"1","to":"2"}` + "\n" + `{"name":"a","from":"2","to":"3"}` + "\n"}, nil,
			`the list command printed "{\"name\":\"a\",\"from\":\"2\",\"to\":\"3\"}", which is no unit: its name is given twice` + updateUnitKeys},
	} {
		t.Run(name, func(t *testing.T) {
			r := newScanRigWithRepo(t)
			r.Run(func(scanPod) (string, int32) {
				return scanTarLog(t, "", "update: result", "update: end", tc.files, tc.links), 0
			})
			_, err := r.Pod.Update(t.Context(), updateRunOf(updateTemplate))
			var app *temporal.ApplicationError
			if err == nil || !strings.HasPrefix(err.Error(), tc.want) || !errors.As(err, &app) || !app.NonRetryable() {
				t.Errorf("err = %v (non-retryable %v), want %s", err, app != nil && app.NonRetryable(), tc.want)
			}
		})
	}
}

// A list that prints more than 500 units is refused.
func TestUpdateRefusesMoreThanFiveHundredUnits(t *testing.T) {
	var b strings.Builder
	for i := range 501 {
		fmt.Fprintf(&b, `{"name":"u%d","from":"1","to":"2"}`+"\n", i)
	}
	r := newScanRigWithRepo(t)
	r.Run(func(scanPod) (string, int32) {
		return scanTarLog(t, "", "update: result", "update: end", map[string]string{"units": b.String()}, nil), 0
	})
	_, err := r.Pod.Update(t.Context(), updateRunOf(updateTemplate))
	if err == nil || !strings.HasPrefix(err.Error(), "the list command printed more than 500 units") {
		t.Errorf("err = %v", err)
	}
}

// A result that is not base64, not gzip or not a tar is refused, the first
// as a failure of the read and the others for good.

// A unit names the packages it moves as OSV names them, which the scan
// matches its findings on; blank lines between units are skipped.
func TestUpdateHandsBackTheUnitsPackages(t *testing.T) {
	units := `{"name":"go","from":"1.26.10","to":"1.26.11","packages":[{"ecosystem":"Go","name":"stdlib"}]}` + "\n\n" + `{"name":"node","from":"24","to":"25"}` + "\n"
	r := newScanRigWithRepo(t)
	r.Run(func(scanPod) (string, int32) {
		return scanTarLog(t, "", "update: result", "update: end", map[string]string{"units": units}, nil), 0
	})
	got, err := r.Pod.Update(t.Context(), updateRunOf(updateTemplate))
	if err != nil {
		t.Fatal(err)
	}
	want := factoryd.UpdateResult{Units: []factoryd.Move{{Group: "go", From: "1.26.10", To: "1.26.11"}, {Group: "node", From: "24", To: "25"}}, Files: map[string][]byte{},
		Packages: map[string][]factoryd.ScanPackage{"go": {{Ecosystem: "Go", Name: "stdlib"}}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("result %+v\nwant %+v", got, want)
	}
}
