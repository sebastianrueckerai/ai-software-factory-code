package upkeep_test

import (
	"net/http"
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

// A name that leaves the pins in force keeps its last pin's build for 30
// days after the unpin is first seen and its other builds go at once, then
// it loses every version and its row. A name still pinned keeps its package.
func TestImagerKeepsAnUnpinnedImagesLastBuildFor30Days(t *testing.T) {
	imagerTest(t, imagerOpts{Images: imagerDemoImages, Edit: imagerBothPinned}, func(r *imagerRig) {
		t := r.T
		_, older := r.Build(imagerBrowserRepo, imagerKeyN("4"), r.Key, 700)
		digestBrowser, last := r.Build(imagerBrowserRepo, imagerKeyBrowser, r.Key, 750)
		r.Edit(map[string]string{imagerDemoFile: strings.Replace(r.File(imagerInfra, "main", imagerDemoFile), imagerSHA('b'), digestBrowser, 1)})
		r.Imager.Policy()
		gone := factoryd.ImagePinRow{Project: "gone-app", Image: "default", Key: imagerKeyDefault, Digest: imagerSHA('9'), Since: time.Now().Add(-time.Hour)}
		r.SavePin(gone)
		old := r.Start.Add(-time.Hour)
		r.AddPackages(imagerBrowserPackage, imagerSorted(older, last), old)
		r.AddPackages(imagerDefaultPackage, []string{imagerKeyDefault}, old)
		r.AddPackages("sandbox-gone-app.default", []string{imagerKeyDefault}, old)
		r.Freeze()

		r.Pass()
		r.Pass()
		if got := r.PackageVersions(imagerBrowserPackage); len(got) != 8 || r.Lists() != 0 {
			t.Fatalf("before the unpin is in force: versions %q, %d lists", got, r.Lists())
		}
		r.Thaw()
		t0 := time.Now()
		r.Pass()
		if got := r.PackageVersions(imagerBrowserPackage); !slices.Equal(got, last) {
			t.Fatalf("the unpinned image keeps %q; want its last build %q", got, last)
		}
		if row, _ := r.Pin("demo-app", "browser"); !row.UnpinnedAt.Equal(t0) || !row.Retained || row.Key != imagerKeyBrowser {
			t.Fatalf("the unpinned row %+v", row)
		}
		imagerAt(r, 30*24*time.Hour-time.Minute)
		r.Pass()
		if got := r.PackageVersions(imagerBrowserPackage); !slices.Equal(got, last) {
			t.Fatalf("29 days on, the unpinned image keeps %q", got)
		}
		imagerAt(r, 30*24*time.Hour)
		r.Pass()
		if got := r.PackageVersions(imagerBrowserPackage); len(got) != 0 {
			t.Fatalf("30 days on, the unpinned image keeps %q", got)
		}
		if _, ok := r.Pin("demo-app", "browser"); ok {
			t.Fatalf("the unpinned image's row is still there")
		}
		if row, _ := r.Pin("demo-app", "default"); row.Key != imagerKeyDefault {
			t.Fatalf("the pinned image's row %+v", row)
		}
		if got := r.PackageVersions(imagerDefaultPackage); !slices.Equal(got, []string{imagerKeyDefault}) {
			t.Fatalf("the pinned image keeps %q", got)
		}
		if row, _ := r.Pin("gone-app", "default"); !slices.Equal(r.PackageVersions("sandbox-gone-app.default"), []string{imagerKeyDefault}) || !imagerRowIs(row, gone) {
			t.Fatalf("a project absent from the version in force: versions %q, row %+v", r.PackageVersions("sandbox-gone-app.default"), row)
		}
	})
}

// A sweep deletes only while infra's main is the commit in force: a pin
// merged there and not loaded yet keeps its build through a retried sweep,
// and no sweep lists the store while main is past the commit.
func TestImagerSweepsOnlyAtTheCommitInForce(t *testing.T) {
	imagerTest(t, imagerOpts{Images: imagerDemoImages}, func(r *imagerRig) {
		t := r.T
		keyOld, keyMid := imagerKeyN("1"), imagerKeyN("2")
		digestOld, old := r.Build(imagerDefaultRepo, keyOld, r.Key, 900)
		digestMid, mid := r.Build(imagerDefaultRepo, keyMid, r.Key, 950)
		digestNew, merged := r.Build(imagerDefaultRepo, imagerKeyDefault, r.Key, 1000)
		imagerPinMain(r, keyMid, digestMid)
		r.SavePin(factoryd.ImagePinRow{Project: "demo-app", Image: "default", Key: keyMid, Digest: digestMid, PreviousKey: keyOld, PreviousDigest: digestOld, Since: time.Now()})
		all := imagerSorted(old, mid, merged)
		r.AddPackages(imagerDefaultPackage, all, r.Start.Add(-time.Hour))
		r.Freeze()
		r.Forge.FailTimes("GET /api/v1/packages/{owner}", 1, http.StatusInternalServerError, `{"message":"boom"}`)

		r.Pass()
		failedList := r.Lists()
		if row, _ := r.Pin("demo-app", "default"); row.Retained || !slices.Equal(r.PackageVersions(imagerDefaultPackage), all) || failedList != 1 {
			t.Fatalf("after the failed list: row %+v, versions %q; want the sweep due, all", row, r.PackageVersions(imagerDefaultPackage))
		}
		r.Pass()
		if p := r.Pulls(); len(p) != 1 || !p[0].Pull.Merged {
			t.Fatalf("pull requests %+v; want the pin of %s merged", p, imagerKeyDefault)
		}
		r.Pass()
		if row, _ := r.Pin("demo-app", "default"); !slices.Equal(r.PackageVersions(imagerDefaultPackage), all) || r.Lists() != failedList || row.Retained {
			t.Fatalf("main past the commit in force: versions %q, %d lists, row %+v; want all, none listed, the sweep due", r.PackageVersions(imagerDefaultPackage), r.Lists(), row)
		}
		r.Thaw()
		r.Pass()
		if got, want := r.PackageVersions(imagerDefaultPackage), imagerSorted(mid, merged); !slices.Equal(got, want) {
			t.Fatalf("versions kept %q; want the merged pin's and the one before", got)
		}
		if row, _ := r.Pin("demo-app", "default"); row.Key != imagerKeyDefault || row.Digest != digestNew || row.PreviousKey != keyMid || !row.Retained {
			t.Fatalf("row %+v", row)
		}
	})
}

// A sweep reads main's head before it lists the store and again before its
// deletes. If a person merged on main or the version in force changed, it
// deletes nothing, and a pass at the commit in force sweeps again.
func TestImagerSweepStopsWhenMainOrTheVersionMoves(t *testing.T) {
	for _, moves := range []string{"version", "main"} {
		t.Run(moves, func(t *testing.T) {
			imagerTest(t, imagerOpts{Images: imagerDemoImages}, func(r *imagerRig) {
				t := r.T
				_, stale := r.Build(imagerDefaultRepo, imagerKeyN("1"), r.Key, 900)
				digest, current := r.Build(imagerDefaultRepo, imagerKeyDefault, r.Key, 1000)
				imagerPinMain(r, imagerKeyDefault, digest)
				r.SavePin(factoryd.ImagePinRow{Project: "demo-app", Image: "default", Key: imagerKeyDefault, Digest: digest,
					PreviousKey: imagerKeyN("3"), PreviousDigest: imagerSHA('3'), Since: time.Now()})
				all := imagerSorted(stale, current)
				r.AddPackages(imagerDefaultPackage, all, r.Start.Add(-time.Hour))
				if moves == "version" {
					r.BeforeList(r.Bump)
				} else {
					r.BeforeList(func() { r.Edit(map[string]string{"factory/routines/weekly-bump.md": "a person's edit\n"}) })
				}

				r.Pass()
				if row, _ := r.Pin("demo-app", "default"); !slices.Equal(r.PackageVersions(imagerDefaultPackage), all) || r.Lists() != 1 || row.Retained {
					t.Fatalf("versions %q, %d lists, row %+v; want all, one list, the sweep due", r.PackageVersions(imagerDefaultPackage), r.Lists(), row)
				}
				r.BeforeList(nil)
				if moves == "main" {
					r.Freeze()
					r.Pass()
					if !slices.Equal(r.PackageVersions(imagerDefaultPackage), all) || r.Lists() != 1 {
						t.Fatalf("main past the commit in force: versions %q, %d lists; want all, no list", r.PackageVersions(imagerDefaultPackage), r.Lists())
					}
					r.Thaw()
				}
				r.Pass()
				if row, _ := r.Pin("demo-app", "default"); !slices.Equal(r.PackageVersions(imagerDefaultPackage), current) || !row.Retained {
					t.Fatalf("at the commit in force: versions %q, row %+v; want %q", r.PackageVersions(imagerDefaultPackage), row, current)
				}
			})
		})
	}
}

// A sweep keeps the build of each image's desired key, pinned or not: the
// build an open pin pull request carries survives, and so does a version
// pushed within dispatchWait, a build in flight.
func TestImagerKeepsTheBuildAPinPullRequestCarries(t *testing.T) {
	imagerTest(t, imagerOpts{Images: imagerDemoImages}, func(r *imagerRig) {
		t := r.T
		keyOld, keyMid := imagerKeyN("1"), imagerKeyN("2")
		digestOld, old := r.Build(imagerDefaultRepo, keyOld, r.Key, 900)
		digestMid, mid := r.Build(imagerDefaultRepo, keyMid, r.Key, 950)
		_, stale := r.Build(imagerDefaultRepo, imagerKeyN("5"), r.Key, 850)
		_, current := r.Build(imagerDefaultRepo, imagerKeyDefault, r.Key, 1000)
		imagerPinMain(r, keyMid, digestMid)
		r.SavePin(factoryd.ImagePinRow{Project: "demo-app", Image: "default", Key: keyMid, Digest: digestMid, PreviousKey: keyOld, PreviousDigest: digestOld, Since: time.Now()})
		inFlight := imagerSHA('7')
		r.AddPackages(imagerDefaultPackage, imagerSorted(old, mid, stale, current), r.Start.Add(-time.Hour))
		r.AddPackage(imagerDefaultPackage, inFlight, time.Now().Add(-time.Minute))

		r.Pass()
		if p := r.Pulls(); len(p) != 1 || p[0].State != "open" {
			t.Fatalf("pull requests %+v; want the pin of %s open", p, imagerKeyDefault)
		}
		if got, want := r.PackageVersions(imagerDefaultPackage), imagerSorted(old, mid, current, []string{inFlight}); !slices.Equal(got, want) {
			t.Fatalf("versions %q; want the pins', the pull request's and the one in flight %q", got, want)
		}
		r.Pass()
		r.Pass()
		if got, want := r.PackageVersions(imagerDefaultPackage), imagerSorted(mid, current, []string{inFlight}); !slices.Equal(got, want) {
			t.Fatalf("once the pull request's pin is in force: versions %q, want %q", got, want)
		}
	})
}

// An image unpinned and then pinned again at its last build is pinned
// anew: its unpin and removal card is cleared, its 30 days start again, and
// the sweep keeps that build.
func TestImagerRepinsAnUnpinnedImage(t *testing.T) {
	imagerTest(t, imagerOpts{Images: imagerDemoImages, Edit: imagerBothPinned}, func(r *imagerRig) {
		t := r.T
		digestBrowser, last := r.Build(imagerBrowserRepo, imagerKeyBrowser, r.Key, 750)
		r.Edit(map[string]string{imagerDemoFile: strings.Replace(r.File(imagerInfra, "main", imagerDemoFile), imagerSHA('b'), digestBrowser, 1)})
		r.Imager.Policy()
		r.AddPackages(imagerBrowserPackage, last, r.Start.Add(-time.Hour))
		r.Pass()
		r.Pass()
		r.Pass()
		row, _ := r.Pin("demo-app", "browser")
		if row.UnpinnedAt.IsZero() {
			t.Fatalf("row %+v; want the unpin seen", row)
		}
		row.RemovalTask = "t-removal"
		r.SavePin(row)
		r.Forge.Commit(imagerDemoRepo, "main", "declare browser", map[string]string{"factory/images.yaml": imagerBothImages})
		r.Pass()
		r.Pass()
		if p := r.Pulls(); len(p) != 2 || !p[1].Pull.Merged {
			t.Fatalf("pull requests %+v; want the second, pinning browser again, merged", p)
		}
		mark := len(r.Registry.Requests())
		time.Sleep(time.Hour)
		r.Pass()
		want := factoryd.ImagePinRow{Project: "demo-app", Image: "browser", Key: imagerKeyBrowser, Digest: digestBrowser, Since: time.Now(), Retained: true}
		if got, _ := r.Pin("demo-app", "browser"); !imagerRowIs(got, want) {
			t.Fatalf("row %+v\nwant %+v", got, want)
		}
		if got := r.PackageVersions(imagerBrowserPackage); !slices.Equal(got, last) {
			t.Fatalf("versions %q; want %q", got, last)
		}
		paths := r.Registry.Requests()[mark:]
		for _, q := range paths {
			if strings.HasSuffix(q.Path, "/manifests/") || strings.HasSuffix(q.Path, "/manifests/sha256-") {
				t.Fatalf("the sweep asked the registry for %s", q)
			}
		}
		if len(paths) == 0 {
			t.Fatal("the sweep read no registry")
		}
	})
}
