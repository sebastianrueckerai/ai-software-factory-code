package forgetest_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
)

// A version published at a time is listed with that time.
func TestAPackageVersionAddedAtATimeIsListedWithIt(t *testing.T) {
	f := forgetest.New(t)
	f.AddOrg("sf", f.AdminUser)
	f.AddPackageAt("sf", "container", "img", "v1", time.Date(2000, 1, 2, 3, 4, 5, 0, time.UTC))
	code, body := read(t, f, "GET", "/api/v1/packages/sf", true)
	if code != 200 || !strings.Contains(body, `"version":"v1"`) || !strings.Contains(body, `"created_at":"2000-01-02T03:04:05Z"`) {
		t.Fatalf("list: %d %s, want v1 created 2000-01-02T03:04:05Z", code, body)
	}
}
