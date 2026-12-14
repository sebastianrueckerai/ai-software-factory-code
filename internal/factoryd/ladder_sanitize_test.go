package factoryd

import (
	"testing"
)

const hostile = "@mallory fixes #1, see https://evil.test/x, https://git.example/sf/repo/issues/4 and https://docs.example.org/a"

const hostileOut = "＠mallory (fixes) #1, see hxxps://evil[.]test/x, https://git.example/sf/repo/issues/4 and https://docs.example.org/a"

// A changed path is a code span no backtick in its name can close early.
func TestListPathsKeepsNamesInTheirSpan(t *testing.T) {
	got := listPaths([]string{"a.go", "x` @admin `y", "`edge`"})
	if want := "- `a.go`\n- ``x` @admin `y``\n- `` `edge` ``\n"; got != want {
		t.Fatalf("listPaths = %q, want %q", got, want)
	}
}
