package policy_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func TestCodePageSettingParsesAndRefusesEachFault(t *testing.T) {
	parse := func(extra string) (policy.ProjectConfig, error) {
		files := fixtureTree(t)
		files["projects/demo-app.yaml"] = append(files["projects/demo-app.yaml"], extra...)
		tree, err := policy.ParseTree(files)
		return tree.Projects["demo-app"], err
	}
	if p, err := parse(""); err != nil || p.CodePage != nil {
		t.Fatalf("absent: %+v, %v", p.CodePage, err)
	}
	for extra, want := range map[string][]string{
		"code_page:\n  hide: [comment_ratio]\n":         {"comment_ratio"},
		"code_page:\n  hide: [churn, no_such_number]\n": {"churn", "no_such_number"},
		"code_page: {}\n": nil,
	} {
		p, err := parse(extra)
		if err != nil || p.CodePage == nil || strings.Join(p.CodePage.Hide, ",") != strings.Join(want, ",") {
			t.Fatalf("%q: %+v, %v, want %v", extra, p.CodePage, err, want)
		}
	}
	for extra, want := range map[string]string{
		"code_page:\n  hide: [\"\"]\n":                 "empty name",
		"code_page:\n  hide: [churn, growth, churn]\n": `names "churn" twice`,
		"code_page:\n  hide: [churn]\n  show: [a]\n":   "show",
	} {
		if _, err := parse(extra); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: error %v, want one naming %q", extra, err, want)
		}
	}
}
