package upkeep_test

import (
	"reflect"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The program clones main at the commit, runs the list, resets what the
// list wrote, runs the apply over the names, and hands back the units, the
// text and what the apply changed and deleted, and nothing the list wrote.
// With no apply command and no names the run lists alone.
func TestUpdateProgramListsResetsAppliesAndHandsBackTheChanges(t *testing.T) {
	scanNeed(t, "git", "tar", "base64", "xargs")
	src, commit := scanGit(t, map[string]string{"a.txt": "a 1\n", "gone.txt": "old\n", "web/package.json": "{}\n"})
	r := newScanRigWithRepo(t)
	r.Run(func(p scanPod) (string, int32) {
		return scanExec(t, p, nil, "REPO_URL=file://"+src, "REPO_COMMIT="+commit)
	})
	file := policy.UpdateFile{
		List:  []string{"sh", "-c", `echo listed >> a.txt; echo stray > stray.txt; echo '{"name":"a","from":"1","to":"2"}'; echo '{"name":"web","from":"1","to":"3"}'; echo 'list ran' >&2`},
		Apply: []string{"sh", "-c", `echo "a 2" > a.txt; rm gone.txt; mkdir -p web/new; echo "$*" > web/new/names.txt; cat "$UPDATE_REFUSED" > refused.json; printf 'Moved a.'`, "sh"},
	}
	units := []factoryd.Move{{Group: "a", From: "1", To: "2"}, {Group: "web", From: "1", To: "3"}}
	run := updateRunOf(file)
	run.Names = []string{"a", "web"}
	run.Refused = map[string]string{"p": "why"}
	got, err := r.Pod.Update(t.Context(), run)
	if err != nil {
		t.Fatal(err)
	}
	want := factoryd.UpdateResult{Units: units, Text: "Moved a.",
		Files: map[string][]byte{"a.txt": []byte("a 2\n"), "web/new/names.txt": []byte("a web\n"), "refused.json": []byte(`{"p":"why"}`)}, Gone: []string{"gone.txt"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("result %+v\nwant %+v", got, want)
	}
	file.Apply = nil
	got, err = r.Pod.Update(t.Context(), updateRunOf(file))
	if want := (factoryd.UpdateResult{Units: units, Files: map[string][]byte{}}); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("a list alone: %+v, %v\nwant %+v", got, err, want)
	}
}

// A command that fails fails the pod with its stderr in the error.
