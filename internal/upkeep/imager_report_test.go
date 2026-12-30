package upkeep_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/registry"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/registrytest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
)

// The gate before the release that refuses the old signatures. The policy pins
// a's image default and b's images default and extra. Only a signature by the
// images key that names the image itself counts; a report that could not read
// every signature, or read no pin, is no proof. The imager has no store, so a
// report that wrote anything would panic.
func TestTheReportOfThePinsAsksTheImagesKeyForEachPinnedName(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	old, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const a, b, extra = "sf/sandbox-a.default", "sf/sandbox-b.default", "sf/sandbox-b.extra"
	pins := map[string]policy.ProjectConfig{
		"a": {Images: map[string]policy.ImagePin{"default": {Digest: imagerSHA('a')}}},
		"b": {Images: map[string]policy.ImagePin{"default": {Digest: imagerSHA('b')}, "extra": {Digest: imagerSHA('c')}}},
	}
	foreign := func(image string, digest byte) string {
		return "NOT YET " + image + ": " + image + "@" + imagerSHA(digest) +
			" carries no signature by this key over this digest and name (1 by another key, over another digest or for another name)\n"
	}
	all := func(r *registrytest.Registry) {
		r.Sign(key, a, imagerSHA('a'))
		r.Sign(key, b, imagerSHA('b'))
		r.Sign(key, extra, imagerSHA('c'))
	}
	for name, tc := range map[string]struct {
		pins map[string]policy.ProjectConfig
		sign func(r *registrytest.Registry)
		away bool
		out  string
		err  string
	}{
		"all signed": {pins, all, false, "3 pinned project images, each signed by project-images\n", ""},
		"one under another name": {pins, func(r *registrytest.Registry) { all(r); r.SignAs(key, b, imagerSHA('b'), a) }, false,
			foreign(b, 'b'), "1 of 3 pinned project images are not signed by project-images"},
		"one that names no image": {pins, func(r *registrytest.Registry) { all(r); r.SignAs(key, a, imagerSHA('a'), "") }, false,
			foreign(a, 'a'), "1 of 3 pinned project images are not signed by project-images"},
		"one by the old key, one unsigned": {pins, func(r *registrytest.Registry) { r.Sign(old, a, imagerSHA('a')); r.Sign(key, b, imagerSHA('b')) }, false,
			foreign(a, 'a') + "NOT YET " + extra + ": " + extra + "@" + imagerSHA('c') + " carries no signature\n", "2 of 3 pinned project images are not signed by project-images"},
		"no pin":         {map[string]policy.ProjectConfig{"a": {}}, all, false, "", "no project image is pinned"},
		"the store away": {pins, all, true, "", "the signature of sf/sandbox-a.default cannot be read: "},
	} {
		t.Run(name, func(t *testing.T) {
			fake := registrytest.New(t)
			tc.sign(fake)
			store := &registry.Registry{BaseURL: fake.URL, User: "puller", Password: "pull-pw"}
			if tc.away {
				store.BaseURL = "http://127.0.0.1:1"
			}
			imager := &upkeep.Imager{Registry: store, Now: time.Now,
				Policy: func() policy.Version { return policy.Version{Tree: policy.Tree{Projects: tc.pins}} },
				Keys:   func(context.Context) ([]*ecdsa.PublicKey, error) { return []*ecdsa.PublicKey{&key.PublicKey}, nil }}
			var out strings.Builder
			err := imager.ReportPins(t.Context(), &out)
			if out.String() != tc.out {
				t.Errorf("it says\n%swant\n%s", out.String(), tc.out)
			}
			if tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.HasPrefix(err.Error(), tc.err)) {
				t.Errorf("error %v, want %q", err, tc.err)
			}
		})
	}
}
