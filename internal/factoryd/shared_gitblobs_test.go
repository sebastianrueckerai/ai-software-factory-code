package factoryd

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"slices"
)

func blobOf(content string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(content)))[:12] }

// changed are the paths whose content differs between a and b.
func changed(a, b map[string]string) []string {
	var out []string
	for _, p := range slices.Compact(slices.Sorted(slices.Values(slices.Concat(slices.Collect(maps.Keys(a)), slices.Collect(maps.Keys(b)))))) {
		va, ina := a[p]
		vb, inb := b[p]
		if va != vb || ina != inb {
			out = append(out, p)
		}
	}
	return out
}
