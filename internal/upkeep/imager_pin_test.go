package upkeep_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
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
	imagerGateWrite  = "POST sf/ai-software-factory-infra/pulls/1/reviews token gate-tok"
	imagerMergeWrite = "POST sf/ai-software-factory-infra/pulls/1/merge token merge-tok"
	imagerPinBranch  = "factory-pins/demo-app"
)

func imagerSHA(c byte) string { return "sha256:" + strings.Repeat(string(c), 64) }

// imagerBothPinned pins demo-app's default and browser images at their
// desired keys.
func imagerBothPinned(main map[string]string) {
	main[imagerDemoFile] = strings.Replace(main[imagerDemoFile], "merge_rule: human\n", "merge_rule: human\nimages:\n"+
		"  browser:\n    digest: "+imagerSHA('b')+"\n    key: "+imagerKeyBrowser+"\n    tools:\n      - chromium\n    egress:\n      - cdn.example.org\n"+
		"  default:\n    digest: "+imagerSHA('d')+"\n    key: "+imagerKeyDefault+"\n    tools:\n      - jq\n", 1)
}

// Two ready images signed by the images key open one pull request from the
// bot's fork that only appends the images block, sorted by name, to the
// project file; the next pass approves it as factory-gate and merges it as
// factory-merge, and a third changes nothing.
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
		writes = append(writes, imagerGateWrite, imagerMergeWrite)
		if got := r.Writes(); !reflect.DeepEqual(got, writes) {
			t.Fatalf("writes %q, want %q", got, writes)
		}
		if got := r.File(imagerInfra, "main", imagerDemoFile); got != before+block {
			t.Fatalf("main's project file:\n%s\nwant:\n%s", got, before+block)
		}
		if p := r.Pulls(); !p[0].Pull.Merged || p[0].Pull.MergedBy != "factory-merge" {
			t.Fatalf("pull request %+v, want merged by factory-merge", p[0])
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

// An image the images key did not sign is never pinned: the pass builds it
// again instead.
func TestImagerPinsNoImageTheImagesKeyDidNotSign(t *testing.T) {
	other, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for name, signer := range map[string]*ecdsa.PrivateKey{"unsigned": nil, "signed by another key": other} {
		t.Run(name, func(t *testing.T) {
			imagerTest(t, imagerOpts{Images: imagerDemoImages}, func(r *imagerRig) {
				t := r.T
				r.Publish(imagerDefaultRepo, imagerKeyDefault, signer, 1000)
				r.Pass()
				if pulls, dispatches := r.Pulls(), r.Dispatches(); len(pulls) != 0 || len(dispatches) != 1 || dispatches[0]["key"] != imagerKeyDefault {
					t.Fatalf("pull requests %+v, dispatches %q; want no pin and the build dispatched again", pulls, dispatches)
				}
			})
		})
	}
}
