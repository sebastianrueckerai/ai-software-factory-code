package projects_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/registrytest"
)

// An index as main CI's dind pushes it: the linux/amd64 image and its
// provenance attestation.
const (
	registryImageManifest = `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"digest":"sha256:c0"},"layers":[{"size":3},{"size":4}]}`
	registryIndexTemplate = `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[` +
		`{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:ATT","platform":{"architecture":"unknown","os":"unknown"},` +
		`"annotations":{"vnd.docker.reference.type":"attestation-manifest"}},` +
		`{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"IMG","platform":{"architecture":"amd64","os":"linux"}}]}`
	registryArmOnlyIndex = `{"schemaVersion":2,"manifests":[{"digest":"sha256:ARM","platform":{"architecture":"arm64","os":"linux"}}]}`
)

func registryFake(t *testing.T) (*registrytest.Registry, *factoryd.Registry) {
	t.Helper()
	r := registrytest.New(t)
	return r, &factoryd.Registry{BaseURL: r.URL, User: r.User, Password: r.Password}
}

func registryToken(t *testing.T, reg *factoryd.Registry) string {
	t.Helper()
	tok, err := reg.Token(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// A tag resolves to the index main CI pushed. Its platform digest is the
// linux/amd64 manifest inside, which a rebuild with no input change repeats
// while the index digest does not. A plain manifest is its own platform
// digest.
func TestATagResolvesToTheIndexAndItsPlatformManifest(t *testing.T) {
	fake, reg := registryFake(t)
	ctx := context.Background()
	index := strings.Replace(registryIndexTemplate, "IMG", registrytest.Digest(registryImageManifest), 1)
	fake.PutManifest("sf/factory-gateway", "abc1234", index)
	fake.PutManifest("sf/factory-gateway", registrytest.Digest(index), index)
	fake.PutManifest("sf/ci-runner", "abc1234", registryImageManifest)
	tok := registryToken(t, reg)

	got, err := reg.Resolve(ctx, tok, "sf/factory-gateway", "abc1234")
	if want := (factoryd.ImageManifest{Digest: registrytest.Digest(index), Platform: registrytest.Digest(registryImageManifest)}); err != nil || got != want {
		t.Fatalf("index %+v, %v; want %+v", got, err, want)
	}
	if got, err := reg.Resolve(ctx, tok, "sf/factory-gateway", registrytest.Digest(index)); err != nil || got.Platform != registrytest.Digest(registryImageManifest) {
		t.Fatalf("by digest %+v, %v", got, err)
	}
	plain := registrytest.Digest(registryImageManifest)
	if got, err := reg.Resolve(ctx, tok, "sf/ci-runner", "abc1234"); err != nil || got != (factoryd.ImageManifest{Digest: plain, Platform: plain}) {
		t.Fatalf("plain manifest %+v, %v", got, err)
	}
	if _, err := reg.Resolve(ctx, tok, "sf/factory-gateway", "fff0000"); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("missing tag: %v", err)
	}
	if n := fake.TokenReads(); n != 1 {
		t.Fatalf("%d token reads for four manifests, want 1", n)
	}
}

// A body that does not hash to the digest asked for is refused, as is an
// index without a linux/amd64 image and a body that is no JSON.
func TestAManifestThatIsNotWhatWasAskedForIsRefused(t *testing.T) {
	fake, reg := registryFake(t)
	ctx := context.Background()
	asked := "sha256:" + strings.Repeat("0", 64)
	fake.Put("sf/worker/manifests/"+asked, registryImageManifest)
	fake.PutManifest("sf/arm", "v1", registryArmOnlyIndex)
	fake.PutManifest("sf/broken", "v1", "{not json")
	tok := registryToken(t, reg)
	for _, c := range []struct{ repository, reference, want string }{
		{"sf/worker", asked, "does not match"},
		{"sf/arm", "v1", "the index has no linux/amd64 image"},
		{"sf/broken", "v1", "sf/broken:v1"},
	} {
		if _, err := reg.Resolve(ctx, tok, c.repository, c.reference); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("Resolve(%s, %s) = %v, want an error holding %q", c.repository, c.reference, err, c.want)
		}
	}
	reg.Password = "wrong"
	if _, err := reg.Token(ctx); err == nil {
		t.Fatal("a refused token read gave a token")
	}
}

// The compressed size of an image is the sum of its layers; the entries of
// an index are the digest of the index and the digests of its manifests,
// and an image manifest names none.
func TestAnImagesLayersAreSummedAndAnIndexListsItsManifests(t *testing.T) {
	fake, reg := registryFake(t)
	ctx := context.Background()
	index := strings.Replace(registryIndexTemplate, "IMG", registrytest.Digest(registryImageManifest), 1)
	fake.PutManifest("sf/x", "v1", index)
	platform := fake.PutManifest("sf/x", registrytest.Digest(registryImageManifest), registryImageManifest)
	tok := registryToken(t, reg)

	if n, err := reg.LayerBytes(ctx, tok, "sf/x", platform); err != nil || n != 7 {
		t.Fatalf("LayerBytes = %d, %v; want 3 + 4", n, err)
	}
	if _, err := reg.LayerBytes(ctx, tok, "sf/x", "sha256:"+strings.Repeat("f", 64)); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("LayerBytes of an unknown digest = %v, want ErrNotFound", err)
	}
	if _, err := reg.LayerBytes(ctx, tok, "sf/x", "v1"); err == nil || !strings.Contains(err.Error(), "not a sha256 digest") {
		t.Fatalf("LayerBytes of a tag = %v, want a refusal of the form", err)
	}
	digest, entries, err := reg.IndexEntries(ctx, tok, "sf/x", "v1")
	if want := []string{"sha256:ATT", registrytest.Digest(registryImageManifest)}; err != nil || digest != registrytest.Digest(index) || !slices.Equal(entries, want) {
		t.Fatalf("IndexEntries = %s, %v, %v; want the index's digest and %v", digest, entries, err, want)
	}
	if digest, entries, err := reg.IndexEntries(ctx, tok, "sf/x", platform); err != nil || digest != platform || len(entries) != 0 {
		t.Fatalf("IndexEntries of an image manifest = %s, %v, %v; want its own digest and none", digest, entries, err)
	}
	if _, _, err := reg.IndexEntries(ctx, tok, "sf/x", "v9"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("IndexEntries of an unknown tag = %v, want ErrNotFound", err)
	}
}

// What cosign 3.1.3 attached to busybox 1.36's manifest on Forgejo 15.0.9
// when it signed it by digest with a test key pair (cosign sign --key, a
// signing config of no services), as Forgejo serves it: the index under the
// referrers tag, its signature manifest and the bundle; and the pair's
// public half.
const (
	registryCosignImage    = "sha256:5b0745afdfec8efe7225bbe20cd87dc9139381e676400707ea979ec5406de3a8"
	registryCosignIndex    = `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[{"mediaType":"application/vnd.oci.image.manifest.v1+json","size":887,"digest":"sha256:4b5596daa39bbb6297be885fdf98db43bc522da211db846589ca25de04a2f15a","artifactType":"application/vnd.dev.sigstore.bundle.v0.3+json"}]}`
	registryCosignManifest = `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.empty.v1+json","size":2,"digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","artifactType":"application/vnd.dev.sigstore.bundle.v0.3+json"},"layers":[{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json","size":659,"digest":"sha256:93da3b2a29e4ca00266738ba81a3e86db77445d29b74fb5a96a04723aaed19f7"}],"annotations":{"dev.sigstore.bundle.content":"dsse-envelope","dev.sigstore.bundle.predicateType":"https://sigstore.dev/cosign/sign/v1","org.opencontainers.image.created":"2026-10-15T07:34:12Z"},"subject":{"mediaType":"application/vnd.docker.distribution.manifest.v2+json","size":527,"digest":"sha256:5b0745afdfec8efe7225bbe20cd87dc9139381e676400707ea979ec5406de3a8"},"artifactType":"application/vnd.dev.sigstore.bundle.v0.3+json"}`
	registryCosignBundle   = `{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json","verificationMaterial":{"publicKey":{"hint":"pqjCYvUzo36pN8kn+i183TcAPg57HOIMeMsfTd0O9+U="}},"dsseEnvelope":{"payload":"eyJfdHlwZSI6Imh0dHBzOi8vaW4tdG90by5pby9TdGF0ZW1lbnQvdjEiLCJzdWJqZWN0IjpbeyJkaWdlc3QiOnsic2hhMjU2IjoiNWIwNzQ1YWZkZmVjOGVmZTcyMjViYmUyMGNkODdkYzkxMzkzODFlNjc2NDAwNzA3ZWE5NzllYzU0MDZkZTNhOCJ9LCJhbm5vdGF0aW9ucyI6e319XSwicHJlZGljYXRlVHlwZSI6Imh0dHBzOi8vc2lnc3RvcmUuZGV2L2Nvc2lnbi9zaWduL3YxIiwicHJlZGljYXRlIjp7fX0=","payloadType":"application/vnd.in-toto+json","signatures":[{"sig":"MEUCIQDAqRuAumvsBa4lN0SqRyIPRg1uFQRS6o2N76nytXkg7AIgYHanS2qkfjwuuzKzjcr1Z51uMKKo22Cx0TRU6/jVhP4="}]}}`
	registryCosignPub      = `-----BEGIN PUBLIC KEY-----
MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEf/5qkPDMKabdDlNqjPLNLtG0KwSp
Grpxt2RYZltAF2CfsgdO7N89OqaQuE68foau1BHJDBWJzDYE0+wSj3sxNQ==
-----END PUBLIC KEY-----
`
)

// The roller rolls an image only with a signature by the factory's key over
// its digest. Cosign's own signature verifies, and so does one the fake
// signed with a key of its own. An image with none, one by another key, one
// whose statement names another image or was altered is refused by name. An
// unreadable registry is an error, no refusal.
func TestAnImageIsRolledOnlyWithTheFactorysSignatureOverItsDigest(t *testing.T) {
	fake, reg := registryFake(t)
	ctx := context.Background()
	key, err := factoryd.ParseSigningKey([]byte(registryCosignPub))
	if err != nil {
		t.Fatal(err)
	}
	other := "sha256:" + strings.Repeat("e", 64)
	tampered := strings.Replace(registryCosignBundle, `"payload":"eyJf`, `"payload":"eyJg`, 1)
	for _, repository := range []string{"sf/img", "sf/copied", "sf/tampered"} {
		image := registryCosignImage
		if repository == "sf/copied" {
			image = other
		}
		bundle := registryCosignBundle
		if repository == "sf/tampered" {
			bundle = tampered
		}
		fake.Put(repository+"/manifests/sha256-"+strings.TrimPrefix(image, "sha256:"), registryCosignIndex)
		fake.Put(repository+"/manifests/"+registrytest.Digest(registryCosignManifest), registryCosignManifest)
		fake.Put(repository+"/blobs/"+registrytest.Digest(registryCosignBundle), bundle)
	}
	tok := registryToken(t, reg)
	if err := reg.Verify(ctx, tok, "sf/img", registryCosignImage, key); err != nil {
		t.Fatalf("cosign's signature: %v", err)
	}
	stranger, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	foreign := func(repository, digest string) string {
		return repository + "@" + digest + " carries no signature by this key over this digest (1 by another key or over another digest)"
	}
	for _, c := range []struct {
		name, repository, digest string
		key                      *ecdsa.PublicKey
		want                     string
	}{
		{"another key", "sf/img", registryCosignImage, &stranger.PublicKey, foreign("sf/img", registryCosignImage)},
		{"no signature", "sf/img", other, key, "sf/img@" + other + " carries no signature"},
		{"copied", "sf/copied", other, key, foreign("sf/copied", other)},
		{"tampered", "sf/tampered", registryCosignImage, key, foreign("sf/tampered", registryCosignImage)},
	} {
		var refusal factoryd.ErrUnsigned
		if err := reg.Verify(ctx, tok, c.repository, c.digest, c.key); !errors.As(err, &refusal) || err.Error() != c.want {
			t.Errorf("%s: %v, want the refusal %q", c.name, err, c.want)
		}
	}
	signer, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	fake.Sign(signer, "sf/made", other)
	if err := reg.Verify(ctx, tok, "sf/made", other, &signer.PublicKey); err != nil {
		t.Fatalf("a signature the fake made: %v", err)
	}
	if err := reg.Verify(ctx, tok, "sf/made", other, &stranger.PublicKey); !errors.As(err, new(factoryd.ErrUnsigned)) {
		t.Fatalf("the same signature against another key = %v, want a refusal", err)
	}
	down := &factoryd.Registry{BaseURL: "http://127.0.0.1:1"}
	if err := down.Verify(ctx, tok, "sf/img", registryCosignImage, key); err == nil || errors.As(err, new(factoryd.ErrUnsigned)) {
		t.Fatalf("an unreachable registry: %v, want an error and no refusal", err)
	}
}

// What a registry lists but cannot serve, or serves unreadable, is no
// signature by the key: the image is refused, never errored, and a digest
// that is no sha256 is an error before any request.
func TestASignatureThatCannotBeReadIsNoSignature(t *testing.T) {
	fake, reg := registryFake(t)
	ctx := context.Background()
	key := &registryKey(t).PublicKey
	digest := "sha256:" + strings.Repeat("c", 64)
	tag := "/manifests/sha256-" + strings.Repeat("c", 64)
	listing := func(entries string) string {
		return `{"manifests":[` + entries + `]}`
	}
	missing := "sha256:" + strings.Repeat("1", 64)
	unparsable := "sha256:" + strings.Repeat("2", 64)
	bundleless := "sha256:" + strings.Repeat("3", 64)
	const bundle = `"artifactType":"application/vnd.dev.sigstore.bundle.v0.3+json"`
	fake.Put("sf/index-broken"+tag, "{not json")
	fake.Put("sf/not-a-bundle"+tag, listing(`{"digest":"sha256:`+strings.Repeat("9", 64)+`","artifactType":"text/plain"}`))
	fake.Put("sf/bad-ref"+tag, listing(`{"digest":"latest",`+bundle+`}`))
	fake.Put("sf/missing"+tag, listing(`{"digest":"`+missing+`",`+bundle+`}`))
	fake.Put("sf/unparsable"+tag, listing(`{"digest":"`+unparsable+`",`+bundle+`}`))
	fake.Put("sf/unparsable/manifests/"+unparsable, "{not json")
	fake.Put("sf/bundleless"+tag, listing(`{"digest":"`+bundleless+`",`+bundle+`}`))
	fake.Put("sf/bundleless/manifests/"+bundleless, `{"layers":[{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json","digest":"sha256:`+strings.Repeat("4", 64)+`"},{"mediaType":"text/plain","digest":"`+missing+`"}]}`)
	tok := registryToken(t, reg)

	for repository, want := range map[string]string{
		"sf/index-broken": "sf/index-broken@" + digest + ": its signature index does not parse",
		"sf/not-a-bundle": "sf/not-a-bundle@" + digest + " carries no signature",
		"sf/bad-ref":      "sf/bad-ref@" + digest + " carries no signature by this key over this digest (1 by",
		"sf/missing":      "sf/missing@" + digest + " carries no signature by this key over this digest (1 by",
		"sf/unparsable":   "sf/unparsable@" + digest + " carries no signature by this key over this digest (1 by",
		"sf/bundleless":   "sf/bundleless@" + digest + " carries no signature by this key over this digest (1 by",
	} {
		err := reg.Verify(ctx, tok, repository, digest, key)
		var refusal factoryd.ErrUnsigned
		if !errors.As(err, &refusal) || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%s: %v, want a refusal beginning %q", repository, err, want)
		}
	}
	if err := reg.Verify(ctx, tok, "sf/img", "latest", key); err == nil || errors.As(err, new(factoryd.ErrUnsigned)) {
		t.Fatalf("a tag as digest = %v, want an error and no refusal", err)
	}
}

func registryKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// The key is cosign.pub as cosign generate-key-pair writes it: a PEM
// PUBLIC KEY of ECDSA on P-256, and nothing else.
func TestTheSigningKeyIsCosignsPublicKeyOnly(t *testing.T) {
	if _, err := factoryd.ParseSigningKey([]byte(registryCosignPub)); err != nil {
		t.Fatalf("cosign.pub: %v", err)
	}
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&p384.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string]string{
		"empty":   "",
		"private": strings.Replace(registryCosignPub, "PUBLIC KEY", "ENCRYPTED SIGSTORE PRIVATE KEY", 2),
		"P-384":   string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})),
		"garbage": strings.Replace(registryCosignPub, "MFkw", "AAAA", 1),
	} {
		if _, err := factoryd.ParseSigningKey([]byte(raw)); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}
