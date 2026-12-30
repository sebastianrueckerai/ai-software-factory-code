package registry_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/registry"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/registrytest"
)

// An index as main CI pushes it: the linux/amd64 image and its
// provenance attestation.
const (
	registryImageManifest = `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"digest":"sha256:c0"},"layers":[{"size":3},{"size":4}]}`
	registryIndexTemplate = `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[` +
		`{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:ATT","platform":{"architecture":"unknown","os":"unknown"},` +
		`"annotations":{"vnd.docker.reference.type":"attestation-manifest"}},` +
		`{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"IMG","platform":{"architecture":"amd64","os":"linux"}}]}`
	registryArmOnlyIndex = `{"schemaVersion":2,"manifests":[{"digest":"sha256:ARM","platform":{"architecture":"arm64","os":"linux"}}]}`
)

func registryFake(t *testing.T) (*registrytest.Registry, *registry.Registry) {
	t.Helper()
	r := registrytest.New(t)
	return r, &registry.Registry{BaseURL: r.URL, User: r.User, Password: r.Password}
}

func registryToken(t *testing.T, reg *registry.Registry) string {
	t.Helper()
	tok, err := reg.Token(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return tok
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
	for _, c := range []struct{ repository, reference string }{
		{"sf/worker", asked},
		{"sf/arm", "v1"},
		{"sf/broken", "v1"},
	} {
		if _, err := reg.Resolve(ctx, tok, c.repository, c.reference); err == nil {
			t.Errorf("Resolve(%s, %s) resolved", c.repository, c.reference)
		}
	}
	reg.Password = "wrong"
	if _, err := reg.Token(ctx); err == nil {
		t.Fatal("a refused token read gave a token")
	}
}

// What cosign 3.1.7 attached to a test image when it signed it by digest with a
// test key pair (cosign sign --key, a signing config of no services, -a
// image=sf/img): the index under the referrers tag, its signature manifest and
// the bundle; and the pair's public half.
const (
	registryCosignImage    = "sha256:f20c43161d73848408ef247f0ec7111b19fe58ffebc0cbcaa0d2c8bda4967268"
	registryCosignIndex    = `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[{"mediaType":"application/vnd.oci.image.manifest.v1+json","size":1014,"digest":"sha256:b087d0d9fb492a93e837d2fb748e4766eded0c4dc0cdc2fb56ab9b32ca81a59a","annotations":{"dev.sigstore.bundle.content":"dsse-envelope","dev.sigstore.bundle.predicateType":"https://sigstore.dev/cosign/sign/v1","org.opencontainers.image.created":"2026-12-29T23:15:30Z"},"artifactType":"application/vnd.dev.sigstore.bundle.v0.3+json"}]}`
	registryCosignManifest = `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.empty.v1+json","size":2,"digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","artifactType":"application/vnd.dev.sigstore.bundle.v0.3+json"},"layers":[{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json","size":679,"digest":"sha256:ebd91ce6c4f1eeee185dc0c9f8bb231403ecc18c0307146303ccf1260af9ffbf","annotations":{"org.opencontainers.image.title":"sha256-ebd91ce6c4f1eeee185dc0c9f8bb231403ecc18c0307146303ccf1260af9ffbf.sigstore.json"}}],"annotations":{"dev.sigstore.bundle.content":"dsse-envelope","dev.sigstore.bundle.predicateType":"https://sigstore.dev/cosign/sign/v1","org.opencontainers.image.created":"2026-12-29T23:15:30Z"},"subject":{"mediaType":"application/vnd.oci.image.manifest.v1+json","size":246,"digest":"sha256:f20c43161d73848408ef247f0ec7111b19fe58ffebc0cbcaa0d2c8bda4967268"},"artifactType":"application/vnd.dev.sigstore.bundle.v0.3+json"}`
	registryCosignBundle   = `{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json","verificationMaterial":{"publicKey":{"hint":"SjhmQqmy4wKuVXk3NfntfmuAug2RdHYoD9sOy4zJqPY="}},"dsseEnvelope":{"payload":"eyJfdHlwZSI6Imh0dHBzOi8vaW4tdG90by5pby9TdGF0ZW1lbnQvdjEiLCJzdWJqZWN0IjpbeyJkaWdlc3QiOnsic2hhMjU2IjoiZjIwYzQzMTYxZDczODQ4NDA4ZWYyNDdmMGVjNzExMWIxOWZlNThmZmViYzBjYmNhYTBkMmM4YmRhNDk2NzI2OCJ9LCJhbm5vdGF0aW9ucyI6eyJpbWFnZSI6InNmL2ltZyJ9fV0sInByZWRpY2F0ZVR5cGUiOiJodHRwczovL3NpZ3N0b3JlLmRldi9jb3NpZ24vc2lnbi92MSIsInByZWRpY2F0ZSI6e319","payloadType":"application/vnd.in-toto+json","signatures":[{"sig":"MEUCIQDlxkb0Yliv5wvtVtYYz7jUwPk9vOclkOML2gCsf9GvQAIgNs+J50xD6SDtpJNhlf6z1LETPZltf9H2QsmcQilBMWY="}]}}`
	registryCosignPub      = `-----BEGIN PUBLIC KEY-----
MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAE0BwzmOPfhYX0cfzjqatSq4ZOdRUW
sQAqdrld3GgcO3OozdQmIe8uI/2Dy1KrbrZ5sQev2Dg9clnnH/uNmHm8Rw==
-----END PUBLIC KEY-----
`
)

// The roller rolls an image only with a signature by the factory's key over
// its digest. Cosign's own signature verifies, and so does one the fake
// signed with a key of its own. An image with none, one by another key, one
// whose statement names another digest, another image's name or no name, or was
// altered, is refused by name. An
// unreadable registry is an error, no refusal.
func TestAnImageIsRolledOnlyWithTheFactorysSignatureOverItsDigest(t *testing.T) {
	fake, reg := registryFake(t)
	ctx := context.Background()
	key, err := registry.ParseSigningKey([]byte(registryCosignPub))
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
	for _, c := range []struct {
		name, repository, digest string
		key                      *ecdsa.PublicKey
	}{
		{"another key", "sf/img", registryCosignImage, &stranger.PublicKey},
		{"no signature", "sf/img", other, key},
		{"copied", "sf/copied", other, key},
		{"tampered", "sf/tampered", registryCosignImage, key},
	} {
		if err := reg.Verify(ctx, tok, c.repository, c.digest, c.key); !errors.As(err, new(registry.ErrUnsigned)) {
			t.Errorf("%s: %v, want a refusal", c.name, err)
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
	if err := reg.Verify(ctx, tok, "sf/made", other, &stranger.PublicKey, &signer.PublicKey); err != nil {
		t.Fatalf("a signature by the second of two keys: %v", err)
	}
	if err := reg.Verify(ctx, tok, "sf/made", other); !errors.As(err, new(registry.ErrUnsigned)) {
		t.Fatalf("a signature against no key = %v, want a refusal", err)
	}
	if err := reg.Verify(ctx, tok, "sf/made", other, &stranger.PublicKey); !errors.As(err, new(registry.ErrUnsigned)) {
		t.Fatalf("the same signature against another key = %v, want a refusal", err)
	}
	// a signed image under another image's name, as who may push but not sign puts it
	for _, name := range []string{"sf/made", ""} {
		fake.SignAs(signer, "sf/gate", other, name)
		if err := reg.Verify(ctx, tok, "sf/gate", other, &signer.PublicKey); !errors.As(err, new(registry.ErrUnsigned)) {
			t.Fatalf("a signature for the name %q = %v, want a refusal", name, err)
		}
	}
	down := &registry.Registry{BaseURL: "http://127.0.0.1:1"}
	if err := down.Verify(ctx, tok, "sf/img", registryCosignImage, key); err == nil || errors.As(err, new(registry.ErrUnsigned)) {
		t.Fatalf("an unreachable registry: %v, want an error and no refusal", err)
	}
}
