package upkeep_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
)

// imagerAt sleeps until d after the start of the test body.
func imagerAt(r *imagerRig, d time.Duration) { time.Sleep(time.Until(r.Start.Add(d))) }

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
		raised := r.Alerts()
		if len(raised) != 1 {
			t.Fatalf("alerts %+v, want one", raised)
		}
		a := raised[0]
		wantReason := "3 builds of sf/sandbox-demo-app.default:" + imagerKeyDefault + " left no image signed by the images key: the builder project-image.yml of sf/ai-software-factory-code failed, its runs say why"
		if a.Kind != alerts.AlertImage || a.Source != "build" || a.Fingerprint != "build sf/sandbox-demo-app.default:"+imagerKeyDefault ||
			a.Detail["project"] != "demo-app" || a.Detail["image"] != "default" || a.Detail["key"] != imagerKeyDefault || a.Detail["dispatches"] != float64(3) || a.Detail["reason"] != wantReason {
			t.Fatalf("alert %+v", a)
		}
	})
}
