package upkeep_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// The store's newest copy is the highest version, its ecosystems the zips of
// its files with a name an ecosystem has, sorted; the versions of every copy
// come newest first.
func TestDatabaseIsTheNewestCopyAndItsEcosystems(t *testing.T) {
	r := newScanRig(t)
	scanCopy(r, "20261105", "Go.zip")
	scanCopy(r, "20261208", "npm.zip", "Go.zip", "notes.txt", "bad name.zip", ".hidden.zip", "PyPI.zip")
	scanCopy(r, "20261201", "Go.zip", "Alpine.zip")
	db, versions, err := r.Pod.Database(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if want := (factoryd.Database{Version: "20261208", Ecosystems: []string{"Go", "PyPI", "npm"}}); !reflect.DeepEqual(db, want) {
		t.Errorf("Database = %+v, want %+v", db, want)
	}
	if want := []string{"20261208", "20261201", "20261105"}; !slices.Equal(versions, want) {
		t.Errorf("versions %v, want %v", versions, want)
	}
	if r.Pod.Forgejo == nil || len(r.Pods()) != 0 {
		t.Errorf("a read of the store created %d pods", len(r.Pods()))
	}
}

// A store with no copy gives the zero Database and no versions.
func TestDatabaseOfAnEmptyStoreIsZero(t *testing.T) {
	r := newScanRig(t)
	db, versions, err := r.Pod.Database(t.Context())
	if err != nil || !reflect.DeepEqual(db, factoryd.Database{}) || versions != nil {
		t.Errorf("Database = %+v %v %v", db, versions, err)
	}
}

// A copy that holds no ecosystem is the newest copy with no ecosystems.
func TestDatabaseWhoseNewestCopyHoldsNoZipHasNoEcosystems(t *testing.T) {
	r := newScanRig(t)
	scanCopy(r, "20261208")
	db, versions, err := r.Pod.Database(t.Context())
	if err != nil || !reflect.DeepEqual(db, factoryd.Database{Version: "20261208"}) || !slices.Equal(versions, []string{"20261208"}) {
		t.Errorf("Database = %+v %v %v", db, versions, err)
	}
}

// Each failed read names what it read, and a missing admin login fails
// before any read.

// The copy pod holds the copy user's package token and reaches OSV's bucket
// and the store alone, says which of the asked ecosystems it could not copy,
// and the store keeps the newest seven copies.
func TestCopyDatabaseCopiesIntoTheDatedCopyAndKeepsTheNewest(t *testing.T) {
	r := newScanRig(t)
	for _, v := range []string{"20261130", "20261201", "20261202", "20261203", "20261204", "20261205", "20261206", "20261207"} {
		scanCopy(r, v, "Go.zip")
	}
	r.Run(func(p scanPod) (string, int32) {
		toks := r.Forge.Tokens(factoryd.UpstreamUser)
		if len(toks) != 1 || !slices.Equal(toks[0].Scopes, []string{"write:package"}) || !strings.HasPrefix(toks[0].Name, "database-copy-") || toks[0].Secret != p.secret["password"] {
			t.Errorf("tokens while the pod runs: %+v", toks)
		}
		scanCopy(r, "20261208", "Go.zip")
		return "copied Go\ndatabase: not copied: npm\ndatabase: not copied: Elsewhere\n", 0
	})
	missed, err := r.Pod.CopyDatabase(t.Context(), "20261208", []string{"Go", "npm"})
	if err != nil || !slices.Equal(missed, []string{"npm"}) {
		t.Fatalf("CopyDatabase = %v, %v: want npm missed", missed, err)
	}
	p := r.Pods()[0]
	if p.name != "database-copy" || p.container()["name"] != "copy" || p.container()["image"] != scanRunnerImage {
		t.Errorf("pod %s, container %v %v", p.name, p.container()["name"], p.container()["image"])
	}
	if want := (map[string]string{"ecosystems": "Go\nnpm\n", "user": factoryd.UpstreamUser, "password": p.secret["password"]}); !reflect.DeepEqual(p.secret, want) || p.secret["password"] == "" {
		t.Errorf("the pod's Secret = %v", p.secret)
	}
	env, _ := json.Marshal(p.container()["env"])
	if want := `[{"name":"UPSTREAM_STORE","value":"` + scanStoreHost + `/upstream"},{"name":"DATABASE_VERSION","value":"20261208"}]`; string(env) != want {
		t.Errorf("env %s, want %s", env, want)
	}
	osv := `{"matchName":"osv-vulnerabilities.storage.googleapis.com"}`
	scanSameJSON(t, "the copy pod's policy", r.Egress(p),
		scanPolicy("database-copy", scanForgeRule, scanFQDNRule(osv), scanEdgeRule, scanDNSRule(osv+`,{"matchName":"`+scanStoreHost+`"}`)))
	if want := []string{"20261130", "20261201"}; !slices.Equal(scanDeleted(r), want) {
		t.Errorf("deleted %v, want the two oldest of nine: %v", scanDeleted(r), want)
	}
	db, versions, err := r.Pod.Database(t.Context())
	if err != nil || !reflect.DeepEqual(db, factoryd.Database{Version: "20261208", Ecosystems: []string{"Go"}}) || len(versions) != 7 {
		t.Errorf("Database = %+v %v %v", db, versions, err)
	}
	if left := r.Forge.Tokens(factoryd.UpstreamUser); len(left) != 0 {
		t.Errorf("tokens left after the run: %+v", left)
	}
	if r.Forge.User(factoryd.UpstreamUser) == nil {
		t.Errorf("the copy's user %s was not made", factoryd.UpstreamUser)
	}
}

// A copy of a version older than the seven kept stays: the run's own copy is
// never the one pruned.
func TestCopyDatabaseKeepsTheCopyItMadeEvenWhenItIsTheOldest(t *testing.T) {
	r := newScanRig(t)
	for _, v := range []string{"20261201", "20261202", "20261203", "20261204", "20261205", "20261206", "20261207", "20261208"} {
		scanCopy(r, v, "Go.zip")
	}
	r.Run(func(scanPod) (string, int32) {
		scanCopy(r, "20261101", "Go.zip")
		return "copied Go\n", 0
	})
	missed, err := r.Pod.CopyDatabase(t.Context(), "20261101", []string{"Go"})
	if err != nil || len(missed) != 0 {
		t.Fatalf("CopyDatabase = %v, %v", missed, err)
	}
	if want := []string{"20261201"}; !slices.Equal(scanDeleted(r), want) {
		t.Errorf("deleted %v, want %v", scanDeleted(r), want)
	}
	if !slices.Contains(scanVersions(r), "20261101") {
		t.Errorf("copies %v lack the run's own", scanVersions(r))
	}
}

// Seven copies or fewer are all kept.
func TestCopyDatabaseDeletesNothingWithinTheSeven(t *testing.T) {
	r := newScanRig(t)
	scanCopy(r, "20261207", "Go.zip")
	r.Run(func(scanPod) (string, int32) {
		scanCopy(r, "20261208", "Go.zip")
		return "copied Go\n", 0
	})
	if _, err := r.Pod.CopyDatabase(t.Context(), "20261208", []string{"Go"}); err != nil {
		t.Fatal(err)
	}
	if len(scanDeleted(r)) != 0 {
		t.Errorf("deleted %v", scanDeleted(r))
	}
}

// A pod that fails returns its exit and its last lines, and prunes nothing.

// A prune that cannot read the store says so, with the ecosystems it did not
// copy still reported.

// With no admin login the copy fails before a pod.
