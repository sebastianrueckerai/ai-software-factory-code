package facefixtures_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/facefixtures"
)

// fixtureOf is the fixture of group and kind.
func fixtureOf(t *testing.T, group, kind string) facefixtures.Fixture {
	t.Helper()
	all := facefixtures.All()
	i := slices.IndexFunc(all, func(fx facefixtures.Fixture) bool { return fx.Group == group && fx.Kind == kind })
	if i < 0 {
		t.Fatalf("no fixture %s/%s", group, kind)
	}
	return all[i]
}
