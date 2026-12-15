package follow_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/follow"
)

// Check is the infra repository's gate before a merge: a value may stay as
// the base holds it or move to the list's line, and anything else a hand
// wrote is refused at its place, as is a new marker behind its line and an
// unmarked digest. Without a base it only counts what is behind.
func TestCheck(t *testing.T) {
	old := dg("0")
	same := "# pin chart temporal\nversion: 1.7.0\n# pin ghcr.io/berriai/litellm\ntag: \"1.1.1@" + old + "\"\n"
	with := func(f, copy string) map[string][]byte {
		return tree(map[string]string{"k8s/f.yaml": f, "k8s/c.yaml": "# pin copy cnpg\n- cnpg.yaml\n", "k8s/cnpg.yaml": copy})
	}
	base := with(same, "old\n")
	for _, tc := range []struct {
		name   string
		tree   map[string][]byte
		behind int
		want   string // the place the refusal names; "" for none
	}{
		{"untouched, all behind", base, 3, ""},
		{"a changed value that is the list's", with("# pin chart temporal\nversion: 1.8.0\n# pin ghcr.io/berriai/litellm\ntag: \"1.1.1@"+old+"\"\n", "old\n"), 2, ""},
		{"a copy that is the list's", with(same, string(copyBytes)), 2, ""},
		{"a changed value that is no line's", with("# pin chart temporal\nversion: 1.7.5\n# pin ghcr.io/berriai/litellm\ntag: \"1.1.1@"+old+"\"\n", "old\n"), 0, "k8s/f.yaml:2"},
		{"a copy changed to other bytes", with(same, "other\n"), 0, "k8s/c.yaml:2"},
		{"a new marker that is behind", with(same+"# pin chart k8s-infra\nversion: 0.1.0\n", "old\n"), 0, "k8s/f.yaml:6"},
		{"an unmarked digest", with(same+"x: "+dg("1")+"\n", "old\n"), 0, "k8s/f.yaml:5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			behind, err := follow.Check(tc.tree, base, all)
			if tc.want == "" {
				if err != nil || behind != tc.behind {
					t.Fatalf("behind %d, err %v; want %d, none", behind, err, tc.behind)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want one naming %s", err, tc.want)
			}
		})
	}
	if behind, err := follow.Check(base, nil, all); err != nil || behind != 3 {
		t.Fatalf("no base: %d, %v", behind, err)
	}
}
