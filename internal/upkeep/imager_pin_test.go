package upkeep_test

import (
	"reflect"
	"strings"
	"testing"
)

const (
	imagerPinBody = "The factory pins the sandbox images that factory/images.yaml of demo-app/demo-app declares. This pull request changes only the images block of factory/projects/demo-app.yaml.\n\n" +
		"The factory merges it itself once it has checked that, and once the tree at its head passes the factory's config check. Otherwise it stays open, and the factory raises an alert that names why.\n"
	imagerForkWrites = "POST sf/ai-software-factory-infra/forks basic factory-agent"
	imagerForkPatch  = "PATCH factory-agent/ai-software-factory-infra basic factory-agent"
	imagerPushWrite  = "POST factory-agent/ai-software-factory-infra/contents basic factory-agent"
	imagerOpenWrite  = "POST sf/ai-software-factory-infra/pulls basic factory-agent"
	imagerMergeWrite = "POST sf/ai-software-factory-infra/pulls/1/merge basic factory-agent"
	imagerPinBranch  = "factory-pins/demo-app"
)

func imagerSHA(c byte) string { return "sha256:" + strings.Repeat(string(c), 64) }

// imagerPinned is a project file edit that pins demo-app's default image at
// its desired key, among comments, and an image images.yaml does not declare.
func imagerPinned(main map[string]string) {
	main[imagerDemoFile] = strings.Replace(main[imagerDemoFile], "merge_rule: human\n",
		"merge_rule: human\n# the pins: factoryd's\nimages:\n  default:\n    digest: "+imagerSHA('d')+"\n    key: "+imagerKeyDefault+"\n    tools:\n      - jq\n"+
			"  old:\n    digest: "+imagerSHA('e')+"\n    key: k-"+strings.Repeat("0", 24)+"\n    tools:\n      - make\n    egress:\n      - old.example.org\n", 1)
}

// imagerBothPinned pins demo-app's default and browser images at their
// desired keys.
func imagerBothPinned(main map[string]string) {
	main[imagerDemoFile] = strings.Replace(main[imagerDemoFile], "merge_rule: human\n", "merge_rule: human\nimages:\n"+
		"  browser:\n    digest: "+imagerSHA('b')+"\n    key: "+imagerKeyBrowser+"\n    tools:\n      - chromium\n    egress:\n      - cdn.example.org\n"+
		"  default:\n    digest: "+imagerSHA('d')+"\n    key: "+imagerKeyDefault+"\n    tools:\n      - jq\n", 1)
}

// Two ready images signed by the images key open one pull request from the
// bot's fork that only appends the images block, sorted by name, to the
// project file; the next pass merges it as the bot, and a third changes nothing.
func TestImagerPinsReadyImagesThroughOnePullRequest(t *testing.T) {
	imagerTest(t, imagerOpts{Images: imagerBothImages}, func(r *imagerRig) {
		t := r.T
		digestDefault := r.Publish(imagerDefaultRepo, imagerKeyDefault, r.Key, 1000, 2345)
		digestBrowser := r.Publish(imagerBrowserRepo, imagerKeyBrowser, r.Key, 5000)
		before := r.File(imagerInfra, "main", imagerDemoFile)
		r.Pass()

		block := "images:\n" +
			"  browser:\n    digest: " + digestBrowser + "\n    key: " + imagerKeyBrowser + "\n    tools:\n      - chromium\n    egress:\n      - cdn.example.org\n" +
			"  default:\n    digest: " + digestDefault + "\n    key: " + imagerKeyDefault + "\n    tools:\n      - jq\n"
		if got := r.File(imagerFork, imagerPinBranch, imagerDemoFile); got != before+block {
			t.Fatalf("the branch's project file:\n%s\nwant:\n%s", got, before+block)
		}
		pulls := r.Pulls()
		if len(pulls) != 1 || pulls[0].Number != 1 || pulls[0].Title != "Image pins for demo-app" || pulls[0].Body != imagerPinBody ||
			pulls[0].State != "open" || pulls[0].Pull.Head != imagerPinBranch || pulls[0].Pull.HeadRepo != imagerFork || pulls[0].Pull.Base != "main" {
			t.Fatalf("pull requests %+v, want #1 open from %s into main", pulls, imagerPinBranch)
		}
		writes := []string{imagerForkWrites, imagerForkPatch, imagerPushWrite, imagerOpenWrite}
		if got := r.Writes(); !reflect.DeepEqual(got, writes) {
			t.Fatalf("writes %q, want %q", got, writes)
		}
		if got := r.File(imagerInfra, "main", imagerDemoFile); got != before {
			t.Fatalf("main's project file changed before the merge:\n%s", got)
		}

		r.Pass()
		writes = append(writes, imagerMergeWrite)
		if got := r.Writes(); !reflect.DeepEqual(got, writes) {
			t.Fatalf("writes %q, want %q", got, writes)
		}
		if got := r.File(imagerInfra, "main", imagerDemoFile); got != before+block {
			t.Fatalf("main's project file:\n%s\nwant:\n%s", got, before+block)
		}
		if p := r.Pulls(); !p[0].Pull.Merged || p[0].Pull.MergedBy != "factory-agent" {
			t.Fatalf("pull request %+v, want merged by the bot", p[0])
		}

		r.Pass()
		if got := r.Writes(); !reflect.DeepEqual(got, writes) {
			t.Fatalf("a pass on the merged pins wrote: %q", got[len(writes):])
		}
		if alerts := r.Alerts(); len(alerts) != 0 {
			t.Fatalf("alerts %+v, want none", alerts)
		}
	})
}

// A pinned name images.yaml no longer declares leaves the block with every
// other byte kept. Once the file is gone the whole block leaves, written in
// place on the open pull request.
func TestImagerDropsAnUndeclaredPin(t *testing.T) {
	imagerTest(t, imagerOpts{Images: imagerDemoImages, Edit: imagerPinned}, func(r *imagerRig) {
		t := r.T
		digest := imagerSHA('d')
		before := r.File(imagerInfra, "main", imagerDemoFile)
		r.Pass()

		head, tail, _ := strings.Cut(before, "# the pins: factoryd's\nimages:\n")
		_, tail, _ = strings.Cut(tail, "      - old.example.org\n")
		if !strings.HasPrefix(tail, "objects: factory\n") {
			t.Fatalf("the fixture moved: %q", tail)
		}
		want := head + "# the pins: factoryd's\nimages:\n  default:\n    digest: " + digest + "\n    key: " + imagerKeyDefault + "\n    tools:\n      - jq\n" + tail
		if got := r.File(imagerFork, imagerPinBranch, imagerDemoFile); got != want {
			t.Fatalf("the branch's project file:\n%s\nwant:\n%s", got, want)
		}
		if got := r.Dispatches(); len(got) != 0 {
			t.Fatalf("dispatches %q: default is built", got)
		}

		r.RemoveImages()
		r.Pass()
		want = head + "# the pins: factoryd's\n" + tail
		if got := r.File(imagerFork, imagerPinBranch, imagerDemoFile); got != want {
			t.Fatalf("the branch without images.yaml:\n%s\nwant:\n%s", got, want)
		}
		writes := []string{imagerForkWrites, imagerForkPatch, imagerPushWrite, imagerOpenWrite, imagerPushWrite}
		if pulls := r.Pulls(); len(pulls) != 1 || pulls[0].State != "open" || !reflect.DeepEqual(r.Writes(), writes) {
			t.Fatalf("pull requests %+v, writes %q; want the one open, %q", pulls, r.Writes(), writes)
		}
		r.Pass()
		if got := r.File(imagerInfra, "main", imagerDemoFile); got != want {
			t.Fatalf("main after the merge:\n%s\nwant:\n%s", got, want)
		}
	})
}
