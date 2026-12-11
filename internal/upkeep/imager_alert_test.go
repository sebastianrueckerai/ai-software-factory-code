package upkeep_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha1"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// imagerBlob is the git blob id of content, as Forgejo names a file's.
func imagerBlob(content string) string {
	return fmt.Sprintf("%x", sha1.Sum(fmt.Appendf(nil, "blob %d\x00%s", len(content), content)))
}

// The configuration repository's tree holds no images file: the imager
// reads none there, whatever its project's agents.
func TestImagerSkipsTheConfigurationRepository(t *testing.T) {
	const file = "factory/projects/ai-software-factory-infra.yaml"
	edit := func(main map[string]string) {
		main[file] = strings.NewReplacer("agents: none", "agents: coder\nprocess: maintenance",
			"tokens: {read: forgejo-config, chat: forgejo-chat}", "tokens: {read: forgejo-config, actions: forgejo-ci-registrar, merge: forgejo-merge, chat: forgejo-chat}").
			Replace(main[file])
	}
	imagerTest(t, imagerOpts{Edit: edit}, func(r *imagerRig) {
		t := r.T
		if c := r.Imager.Policy().Projects["ai-software-factory-infra"]; c.Agents != policy.AgentsCoder {
			t.Fatalf("the infra project's agents = %q, want coder", c.Agents)
		}
		r.Forge.Commit(imagerInfra, "main", "an images file", map[string]string{"factory/images.yaml": imagerDemoImages})
		r.Pass()
		if got := r.Dispatches(); len(got) != 0 {
			t.Fatalf("dispatches %q, want none", got)
		}
	})
}

// An invalid images.yaml raises one alert per blob, however many passes
// read it, and the project's pins stay: no pull request, no dispatch.
func TestImagerAlertsAnInvalidFileOnce(t *testing.T) {
	bad := "images:\n  default:\n    apt: [\"jq;rm\"]\n"
	imagerTest(t, imagerOpts{Images: bad, Edit: imagerPinned}, func(r *imagerRig) {
		t := r.T
		r.Pass()
		r.Pass()
		alerts := r.Alerts()
		want := map[string]any{"project": "demo-app", "repository": "demo-app/demo-app", "blob": imagerBlob(bad),
			"findings": []any{`image "default": apt "jq;rm" must match ^[a-z0-9][a-z0-9+.-]+$ (a Debian package name without a version)`}}
		if len(alerts) != 1 || alerts[0].Kind != factoryd.AlertImage || alerts[0].Source != "file" ||
			alerts[0].Fingerprint != "demo-app factory/images.yaml "+imagerBlob(bad) || !reflect.DeepEqual(alerts[0].Detail, want) {
			t.Fatalf("alerts %+v, want one with detail %v", alerts, want)
		}
		if pulls, dispatches, writes := r.Pulls(), r.Dispatches(), r.Forge.Calls(); len(pulls)+len(dispatches)+len(writes) != 0 {
			t.Fatalf("pull requests %+v, dispatches %q, writes %q; want none", pulls, dispatches, writes)
		}
		worse := bad + "  x:\n    apt: []\n"
		r.Forge.Commit(imagerDemoRepo, "main", "worse", map[string]string{"factory/images.yaml": worse})
		r.Pass()
		if alerts := r.Alerts(); len(alerts) != 2 || alerts[1].Fingerprint != "demo-app factory/images.yaml "+imagerBlob(worse) {
			t.Fatalf("alerts %+v, want a second for the new blob", alerts)
		}
	})
}

// A tag signed by the factory's key is not ready: the images key alone
// makes a project image, so the pass builds it again.
func TestImagerTakesTheImagesKeyOnly(t *testing.T) {
	imagerTest(t, imagerOpts{Images: imagerDemoImages}, func(r *imagerRig) {
		t := r.T
		factoryKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		r.Publish(imagerDefaultRepo, imagerKeyDefault, factoryKey, 1000)
		r.Pass()
		if pulls, dispatches := r.Pulls(), r.Dispatches(); len(pulls) != 0 || len(dispatches) != 1 {
			t.Fatalf("pull requests %+v, dispatches %q; want none, one", pulls, dispatches)
		}
	})
}

// An image above policy.MaxImageBytes compressed raises one alert and is
// never pinned, nor built again. The registry sums an index's linux/amd64
// manifest's layers for it.
func TestImagerRefusesAnImageTooLarge(t *testing.T) {
	imagerTest(t, imagerOpts{Images: imagerDemoImages}, func(r *imagerRig) {
		t := r.T
		digest := r.Publish(imagerDefaultRepo, imagerKeyDefault, r.Key, 3<<30, 1<<30+1)
		r.Pass()
		r.Pass()
		want := map[string]any{"project": "demo-app", "image": "default", "digest": digest, "bytes": float64(4<<30 + 1), "max": float64(policy.MaxImageBytes)}
		alerts := r.Alerts()
		if len(alerts) != 1 || alerts[0].Kind != factoryd.AlertImage || alerts[0].Source != "size" ||
			alerts[0].Fingerprint != imagerDefaultRepo+"@"+digest || !reflect.DeepEqual(alerts[0].Detail, want) {
			t.Fatalf("alerts %+v, want one with detail %v", alerts, want)
		}
		if pulls, dispatches, writes := r.Pulls(), r.Dispatches(), r.Forge.Calls(); len(pulls)+len(dispatches)+len(writes) != 0 {
			t.Fatalf("pull requests %+v, dispatches %q, writes %q; want none", pulls, dispatches, writes)
		}
	})
}

// An image at exactly policy.MaxImageBytes is pinned: the registry's
// size is the sum of the layers of the platform's manifest, not the config.
func TestImagerPinsAnImageAtTheSizeLimit(t *testing.T) {
	imagerTest(t, imagerOpts{Images: imagerDemoImages}, func(r *imagerRig) {
		t := r.T
		r.Publish(imagerDefaultRepo, imagerKeyDefault, r.Key, 3<<30, 1<<30)
		r.Pass()
		if pulls, alerts := r.Pulls(), r.Alerts(); len(pulls) != 1 || len(alerts) != 0 {
			t.Fatalf("pull requests %+v, alerts %+v; want the pin's pull request, none", pulls, alerts)
		}
	})
}

// withImages replaces the top-level images block of a project file and
// keeps every other byte, comments included. With no block it appends one.
func TestImagerWritesTheBlockKeepingEveryOtherByte(t *testing.T) {
	const old = "  old:\n    digest: sha256:" + "0000000000000000000000000000000000000000000000000000000000000000" + "\n"
	const oldKey = "    key: k-000000000000000000000000\n    tools: [make]\n"
	anchor := "merge_rule: human\n"
	for _, c := range []struct {
		name string
		// file is the project file on main, from the fixture's; want the
		// branch's, from the digest of the published image.
		file func(orig string) string
		want func(orig, block string) string
	}{
		{"replaced between comments",
			func(o string) string {
				return strings.Replace(o, anchor, anchor+"# before\nimages:\n"+old+"\n  # inside\n"+oldKey+"\n# after\n", 1)
			},
			func(o, b string) string { return strings.Replace(o, anchor, anchor+"# before\n"+b+"\n# after\n", 1) }},
		{"at the end",
			func(o string) string { return o + "# before\nimages:\n" + old + oldKey + "  # trailing\n" },
			func(o, b string) string { return o + "# before\n" + b }},
		{"appended after a last line without newline",
			func(o string) string { return strings.TrimSuffix(o, "\n") },
			func(o, b string) string { return strings.TrimSuffix(o, "\n") + "\n" + b }},
	} {
		t.Run(c.name, func(t *testing.T) {
			var orig string
			edit := func(main map[string]string) {
				orig = main[imagerDemoFile]
				main[imagerDemoFile] = c.file(orig)
			}
			imagerTest(t, imagerOpts{Images: imagerDemoImages, Edit: edit, Unsigned: true}, func(r *imagerRig) {
				t := r.T
				digest := r.Publish(imagerDefaultRepo, imagerKeyDefault, r.Key, 1000)
				r.Pass()
				block := "images:\n  default:\n    digest: " + digest + "\n    key: " + imagerKeyDefault + "\n    tools:\n      - jq\n"
				if got, want := r.File(imagerFork, imagerPinBranch, imagerDemoFile), c.want(orig, block); got != want {
					t.Fatalf("the branch's project file:\n%q\nwant\n%q", got, want)
				}
			})
		})
	}
}
