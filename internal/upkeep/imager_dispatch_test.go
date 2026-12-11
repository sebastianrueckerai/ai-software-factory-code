package upkeep_test

import (
	"encoding/base64"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

const imagerNoManifest = `{"errors":[{"code":"MANIFEST_UNKNOWN"}]}`

// imagerAt sleeps until d after the start of the test body.
func imagerAt(r *imagerRig, d time.Duration) { time.Sleep(time.Until(r.Start.Add(d))) }

// imagerBuildRow is when the imager dispatched the build of image's key of
// demo-app last, how many dispatches it counted, and when it read the key.
func imagerBuildRow(t *testing.T, r *imagerRig, image, key string) (dispatched time.Time, n int, read time.Time) {
	t.Helper()
	dispatched, n, err := r.Store.ImageDispatches(r.Ctx, "demo-app", image, key)
	if err != nil {
		t.Fatal(err)
	}
	if read, err = r.Store.ImageReadAt(r.Ctx, "demo-app", image, key); err != nil {
		t.Fatal(err)
	}
	return dispatched, n, read
}

// A declared image the store lacks is built by one dispatch of the code
// repository's project-image.yml with the file, the base and the key; the
// same key is not asked again within 45 minutes, and is after.
func TestImagerDispatchesAnUnbuiltImageOnce(t *testing.T) {
	imagerTest(t, imagerOpts{Images: imagerDemoImages}, func(r *imagerRig) {
		t := r.T
		inputs := map[string]string{"base": imagerBase, "file": base64.StdEncoding.EncodeToString([]byte(imagerDemoImages)),
			"image": "default", "key": imagerKeyDefault, "project": "demo-app"}
		r.Pass()
		t0 := time.Now()
		if got := r.Dispatches(); !reflect.DeepEqual(got, []map[string]string{inputs}) {
			t.Fatalf("dispatches %q, want one with %q", got, inputs)
		}
		if got := r.Forge.Calls(); len(got) != 1 || got[0] != "POST /api/v1/repos/sf/ai-software-factory-code/actions/workflows/project-image.yml/dispatches token ci-tok" {
			t.Fatalf("writes %q, want the one dispatch by the builder's token", got)
		}
		if d, n, read := imagerBuildRow(t, r, "default", imagerKeyDefault); !d.Equal(t0) || n != 1 || !read.Equal(t0) {
			t.Fatalf("row dispatched %v x%d read %v, want once at %v and read then", d, n, read, t0)
		}

		time.Sleep(44 * time.Minute)
		r.Pass()
		if got := r.Dispatches(); len(got) != 1 {
			t.Fatalf("44 minutes on: %d dispatches, want the one", len(got))
		}
		if d, n, read := imagerBuildRow(t, r, "default", imagerKeyDefault); !d.Equal(t0) || n != 1 || !read.Equal(t0.Add(44*time.Minute)) {
			t.Fatalf("row dispatched %v x%d read %v, want once at %v, read at 44 minutes", d, n, read, t0)
		}

		time.Sleep(2 * time.Minute)
		r.Pass()
		if got := r.Dispatches(); !reflect.DeepEqual(got, []map[string]string{inputs, inputs}) {
			t.Fatalf("46 minutes on: dispatches %q, want the second", got)
		}
		if got, alerts := len(r.Forge.Calls()), r.Alerts(); got != 2 || len(alerts) != 0 {
			t.Fatalf("%d writes, alerts %+v: want the two dispatches only", got, alerts)
		}
	})
}

// A pin at its desired key whose build the store lacks, as after a re-seed,
// is built again: the pass dispatches it, and once the store holds the key
// signed, pins the digest the build made.
func TestImagerRebuildsAPinTheStoreLacks(t *testing.T) {
	imagerTest(t, imagerOpts{Images: imagerBothImages, Edit: imagerBothPinned, Unsigned: true}, func(r *imagerRig) {
		t := r.T
		r.Pass()
		got := r.Dispatches()
		if len(got) != 2 || got[0]["key"] != imagerKeyBrowser || got[1]["key"] != imagerKeyDefault || len(r.Forge.Calls()) != 2 {
			t.Fatalf("dispatches %q, writes %q; want both images built again and nothing else", got, r.Forge.Calls())
		}

		digestBrowser := r.Publish(imagerBrowserRepo, imagerKeyBrowser, r.Key, 5000)
		r.Publish(imagerDefaultRepo, imagerKeyDefault, r.Key, 1000)
		r.Pass()
		if got := r.File(imagerFork, imagerPinBranch, imagerDemoFile); !strings.Contains(got, "    digest: "+digestBrowser+"\n    key: "+imagerKeyBrowser+"\n") {
			t.Fatalf("the pin branch's project file:\n%s\nwant browser at %s", got, digestBrowser)
		}
	})
}

// A verified digest stays verified for an hour: a store lost while
// factoryd runs is built again at the first pass past the hour.
func TestImagerRebuildsAStoreLostWhileRunning(t *testing.T) {
	imagerTest(t, imagerOpts{Images: imagerBothImages, Edit: imagerBothPinned}, func(r *imagerRig) {
		t := r.T
		r.Pass()
		r.Registry.Fail("GET /v2/sf/", http.StatusNotFound, imagerNoManifest)
		imagerAt(r, 59*time.Minute)
		r.Pass()
		if got := r.Dispatches(); len(got) != 0 {
			t.Fatalf("within the hour: dispatches %q, want none", got)
		}
		imagerAt(r, time.Hour)
		r.Pass()
		if got := r.Dispatches(); len(got) != 2 {
			t.Fatalf("after the hour: dispatches %q, want both images built again", got)
		}
	})
}

// Once a key's signed build lands, its failed dispatches are forgotten: a
// later loss of the store builds it again at once, with no alert, however
// many dispatches it took before.
func TestImagerForgetsFailedBuildsOnceTheKeyLands(t *testing.T) {
	imagerTest(t, imagerOpts{Images: imagerDemoImages}, func(r *imagerRig) {
		t := r.T
		for n := range 3 {
			imagerAt(r, time.Duration(n)*46*time.Minute)
			r.Pass()
		}
		imagerAt(r, 3*46*time.Minute)
		r.Publish(imagerDefaultRepo, imagerKeyDefault, r.Key, 1000)
		r.Pass()
		r.Pass()
		if _, n, _ := imagerBuildRow(t, r, "default", imagerKeyDefault); n != 0 {
			t.Fatalf("dispatches counted after the build landed = %d, want 0", n)
		}

		r.Registry.Fail("GET /v2/sf/", http.StatusNotFound, imagerNoManifest)
		imagerAt(r, 3*46*time.Minute+time.Hour)
		r.Pass()
		if _, n, _ := imagerBuildRow(t, r, "default", imagerKeyDefault); len(r.Dispatches()) != 4 || len(r.Alerts()) != 0 || n != 1 {
			t.Fatalf("after the store's loss: %d dispatches, alerts %+v, %d counted; want the fourth, none, one counted", len(r.Dispatches()), r.Alerts(), n)
		}
	})
}

// A dispatch Forgejo refuses records no build; once it has failed for 45
// minutes, the pass raises one alert naming why.
func TestImagerAlertsADispatchThatFails(t *testing.T) {
	imagerTest(t, imagerOpts{Images: imagerDemoImages}, func(r *imagerRig) {
		t := r.T
		r.Forge.Fail("POST /api/v1/repos/sf/ai-software-factory-code/actions/workflows/{w}/dispatches", http.StatusForbidden, `{"message":"forbidden"}`)
		for _, after := range []time.Duration{0, 44 * time.Minute, 45 * time.Minute, 90 * time.Minute} {
			imagerAt(r, after)
			r.Pass()
			if got := len(r.Alerts()); got != 0 && after < 45*time.Minute || got != 1 && after >= 45*time.Minute {
				t.Fatalf("%v on: alerts %+v", after, r.Alerts())
			}
		}
		a := r.Alerts()[0]
		reason, _ := a.Detail["reason"].(string)
		if a.Kind != factoryd.AlertImage || a.Source != "dispatch" || a.Fingerprint != "dispatch sf/sandbox-demo-app.default:"+imagerKeyDefault ||
			!strings.HasPrefix(reason, "the dispatch of project-image.yml of sf/ai-software-factory-code for sf/sandbox-demo-app.default:"+imagerKeyDefault+" has failed since "+r.Start.Format(time.RFC3339)+": ") {
			t.Fatalf("alert %+v", a)
		}
		if _, n, _ := imagerBuildRow(t, r, "default", imagerKeyDefault); n != 0 || len(r.Dispatches()) != 0 {
			t.Fatalf("%d dispatches counted, %d made; want none", n, len(r.Dispatches()))
		}
	})
}

// After buildTries dispatches of one key leave no signed image, the pass
// raises one alert naming the project, image and key and that the builder
// failed, and asks again once a day from the last dispatch.
func TestImagerAlertsABuildThatNeverLands(t *testing.T) {
	imagerTest(t, imagerOpts{Images: imagerDemoImages}, func(r *imagerRig) {
		t := r.T
		for n := range 5 {
			imagerAt(r, time.Duration(n)*46*time.Minute)
			r.Pass()
			if got := len(r.Alerts()); got != 0 && n < 3 || got != 1 && n >= 3 {
				t.Fatalf("pass %d: alerts %+v", n+1, r.Alerts())
			}
		}
		if got := len(r.Dispatches()); got != 3 {
			t.Fatalf("%d dispatches, want 3: none for a day after the third", got)
		}
		third := 2 * 46 * time.Minute
		for _, c := range []struct {
			at   time.Duration
			want int
		}{{24*time.Hour - time.Minute, 3}, {24 * time.Hour, 4}, {24*time.Hour + 46*time.Minute, 4}} {
			imagerAt(r, third+c.at)
			r.Pass()
			if got := len(r.Dispatches()); got != c.want {
				t.Fatalf("%v after the third: %d dispatches, want %d", c.at, got, c.want)
			}
		}
		alerts := r.Alerts()
		if len(alerts) != 1 {
			t.Fatalf("alerts %+v, want one", alerts)
		}
		a := alerts[0]
		wantReason := "3 builds of sf/sandbox-demo-app.default:" + imagerKeyDefault + " left no image signed by the images key: the builder project-image.yml of sf/ai-software-factory-code failed, its runs say why"
		if a.Kind != factoryd.AlertImage || a.Source != "build" || a.Fingerprint != "build sf/sandbox-demo-app.default:"+imagerKeyDefault ||
			a.Detail["project"] != "demo-app" || a.Detail["image"] != "default" || a.Detail["key"] != imagerKeyDefault || a.Detail["dispatches"] != float64(3) || a.Detail["reason"] != wantReason {
			t.Fatalf("alert %+v", a)
		}
	})
}
