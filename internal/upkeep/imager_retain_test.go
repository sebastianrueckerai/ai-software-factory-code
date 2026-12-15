package upkeep_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

const (
	imagerDefaultPackage = "sandbox-demo-app.default"
	imagerBrowserPackage = "sandbox-demo-app.browser"
)

// imagerKeyN is a build key no image of the fixture has, n repeated.
func imagerKeyN(n string) string { return "k-" + strings.Repeat(n, 24) }

// imagerRowIs is whether row is want, its times compared as instants.
func imagerRowIs(row, want factoryd.ImagePinRow) bool {
	same := row.Since.Equal(want.Since) && row.UnpinnedAt.Equal(want.UnpinnedAt) && row.CheckedAt.Equal(want.CheckedAt)
	row.Since, row.UnpinnedAt, row.CheckedAt = time.Time{}, time.Time{}, time.Time{}
	want.Since, want.UnpinnedAt, want.CheckedAt = time.Time{}, time.Time{}, time.Time{}
	return same && reflect.DeepEqual(row, want)
}

// imagerPinMain commits a pin of demo-app's default image on main, after
// the project file's other lines, and has the policy read it.
func imagerPinMain(r *imagerRig, key, digest string) {
	r.Edit(map[string]string{imagerDemoFile: r.File(imagerInfra, "main", imagerDemoFile) +
		"images:\n  default:\n    digest: " + digest + "\n    key: " + key + "\n    tools: [jq]\n"})
	r.Imager.Policy()
}

// imagerSorted is the concatenation of lists, sorted.
func imagerSorted(lists ...[]string) []string {
	out := slices.Concat(lists...)
	slices.Sort(out)
	return out
}

// Once a pin is in force the next pass keeps exactly the pinned build and
// the one pinned before it, each with its signature, and deletes every
// other version once. A pin first seen keeps its package as it is.
func TestImagerKeepsThePinnedAndThePreviousBuild(t *testing.T) {
	imagerTest(t, imagerOpts{Images: imagerDemoImages}, func(r *imagerRig) {
		t := r.T
		keyOld, keyAncient, keyUnsigned := imagerKeyN("1"), imagerKeyN("0"), imagerKeyN("2")
		_, ancient := r.Build(imagerDefaultRepo, keyAncient, r.Key, 800)
		digestOld, old := r.Build(imagerDefaultRepo, keyOld, r.Key, 900)
		_, unsigned := r.Build(imagerDefaultRepo, keyUnsigned, nil, 950)
		digestNew, current := r.Build(imagerDefaultRepo, imagerKeyDefault, r.Key, 1000)
		if len(ancient) != 4 || len(old) != 4 || len(unsigned) != 2 || len(current) != 4 {
			t.Fatalf("builds: %q %q %q %q", ancient, old, unsigned, current)
		}
		imagerPinMain(r, keyOld, digestOld)
		all := imagerSorted(ancient, old, unsigned, current)
		r.AddPackages(imagerDefaultPackage, all, r.Start.Add(-time.Hour))
		r.AddPackages(imagerDefaultPackage+"2", []string{keyAncient}, r.Start.Add(-time.Hour))
		r.Freeze()

		r.Pass()
		r.Pass()
		if p := r.Pulls(); len(p) != 1 || !p[0].Pull.Merged {
			t.Fatalf("pull requests %+v; want the pin merged", p)
		}
		if got := r.PackageVersions(imagerDefaultPackage); !slices.Equal(got, all) || r.Lists() != 0 {
			t.Fatalf("before the merged pin is in force: versions %q, %d lists; want all, none", got, r.Lists())
		}
		r.Thaw()
		r.Pass()
		if got, want := r.PackageVersions(imagerDefaultPackage), imagerSorted(old, current); !slices.Equal(got, want) {
			t.Fatalf("versions kept %q\nwant the pinned build's %q and the previous one's %q", got, current, old)
		}
		if got := r.PackageVersions(imagerDefaultPackage + "2"); !slices.Equal(got, []string{keyAncient}) {
			t.Fatalf("another package lost versions: %q", got)
		}
		want := factoryd.ImagePinRow{Project: "demo-app", Image: "default", Key: imagerKeyDefault, Digest: digestNew, PreviousKey: keyOld, PreviousDigest: digestOld,
			Since: time.Now(), Retained: true}
		if got, _ := r.Pin("demo-app", "default"); !imagerRowIs(got, want) {
			t.Fatalf("row %+v\nwant %+v", got, want)
		}
		lists := r.Lists()
		r.Pass()
		if r.Lists() != lists {
			t.Fatalf("a pass with the pin unchanged listed the store again")
		}
	})
}
