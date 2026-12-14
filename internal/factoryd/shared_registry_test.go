package factoryd

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
)

// testCosignKey signs the images the roller's tests publish, as main CI's
// key signs them.
var testCosignKey, _ = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
