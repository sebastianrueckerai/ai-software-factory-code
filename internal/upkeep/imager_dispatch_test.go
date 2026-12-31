package upkeep_test

import (
	"context"
	"errors"
	"maps"
	"strings"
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
		wantReason := "3 tries to build sf/sandbox-demo-app.default:" + imagerKeyDefault + " left no image signed by the images key: the builder project-image.yml of sf/ai-software-factory-code failed, its runs say why"
		if a.Kind != alerts.AlertImage || a.Source != "build" || a.Fingerprint != "build sf/sandbox-demo-app.default:"+imagerKeyDefault ||
			a.Detail["project"] != "demo-app" || a.Detail["image"] != "default" || a.Detail["key"] != imagerKeyDefault || a.Detail["dispatches"] != float64(3) || a.Detail["reason"] != wantReason {
			t.Fatalf("alert %+v", a)
		}
	})
}

// A build that cannot start for 45 minutes raises one alert that names the step
// that failed, here the copy of its outside files.
func TestImagerNamesTheStepThatKeepsABuildFromStarting(t *testing.T) {
	tool := "images:\n  default:\n    upstream:\n      - {name: tool, url: \"https://github.com/a/tool\", sha256: " + strings.Repeat("a", 64) + ", to: /usr/local/bin/tool}\n"
	imagerTest(t, imagerOpts{Images: tool}, func(r *imagerRig) {
		t := r.T
		r.Forge.Commit(imagerCode, "main", "the copy's files", map[string]string{"scripts/upstream-copy": "copy\n", "scripts/upstream-files": "files\n",
			"upstream-images.txt": "main's images\n", "upstream-files.txt": "main's files\n", "go.mod": "mod\n", "go.sum": "sum\n",
			"opencode-plugin/package.json": "{}\n", "opencode-plugin/package-lock.json": "{}\n"})
		r.Imager.Copy = func(context.Context, map[string][]byte) ([]string, error) { return nil, errors.New("no pod") }
		r.Pass()
		imagerAt(r, 46*time.Minute)
		r.Pass()
		raised := r.Alerts()
		if len(raised) != 1 || raised[0].Source != "dispatch" ||
			!strings.HasSuffix(raised[0].Detail["reason"].(string), ": the copy of its outside files into the store failed: no pod") {
			t.Fatalf("alerts %+v, want one that names the copy", raised)
		}
	})
}

// An image's outside files are copied into the store before its build is asked
// for, by the scripts of the builder's main. A file that the copy cannot make
// asks for no build and counts as one that failed: the alert names the file. A
// copy that does not run at all is tried again at the next pass.
func TestImagerCopiesAnImagesFilesBeforeItsBuild(t *testing.T) {
	tool := "images:\n  default:\n    upstream:\n      - {name: tool, url: \"https://github.com/a/tool\", sha256: " + strings.Repeat("a", 64) + ", to: /usr/local/bin/tool}\n"
	scripts := map[string]string{"scripts/upstream-copy": "copy\n", "scripts/upstream-files": "files\n", "upstream-images.txt": "main's images\n", "upstream-files.txt": "main's files\n",
		"go.mod": "mod\n", "go.sum": "sum\n", "opencode-plugin/package.json": "{}\n", "opencode-plugin/package-lock.json": "{}\n"}
	imagerTest(t, imagerOpts{Images: tool}, func(r *imagerRig) {
		t := r.T
		r.Forge.Commit(imagerCode, "main", "the copy's files", scripts)
		var copied map[string][]byte
		var findings []string
		err := errors.New("no pod")
		r.Imager.Copy = func(_ context.Context, files map[string][]byte) ([]string, error) {
			copied = maps.Clone(files)
			return findings, err
		}
		r.Pass()
		if copied == nil || len(r.Dispatches()) != 0 {
			t.Fatalf("a copy that did not run left %d dispatches, want none", len(r.Dispatches()))
		}
		line := "tool " + strings.Repeat("a", 64) + " tool https://github.com/a/tool " + strings.Repeat("a", 64) + "\n"
		if string(copied["upstream-files.txt"]) != line || len(copied["upstream-images.txt"]) != 0 || string(copied["scripts/upstream-files"]) != "files\n" || len(copied) != 8 {
			t.Fatalf("the copy reads %q, want the image's one file with main's scripts", copied)
		}
		findings, err = []string{"upstream-files: tool: gone"}, nil
		for n := range 4 {
			imagerAt(r, time.Duration(n+1)*46*time.Minute)
			r.Pass()
		}
		raised := r.Alerts()
		if len(raised) != 1 || len(r.Dispatches()) != 0 || !strings.HasSuffix(raised[0].Detail["reason"].(string), "the store lacks a file it reads: upstream-files: tool: gone") {
			t.Fatalf("alerts %+v, %d dispatches; want one alert that names the file, and no build", raised, len(r.Dispatches()))
		}
		findings = nil
		imagerAt(r, 48*time.Hour)
		r.Pass()
		if got := r.Dispatches(); len(got) != 1 || got[0]["image"] != "default" {
			t.Fatalf("dispatches %v, want the build once its files are in the store", got)
		}
	})
}
