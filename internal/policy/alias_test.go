package policy_test

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The schemas resolve ToolAliases once per process, so the test runs alone
// in a child of the test binary that sets the table before any parse.
func TestLoaderCanonicalisesPolicyChatAndClassTools(t *testing.T) {
	if os.Getenv("POLICY_ALIAS_CHILD") == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.count=1")
		cmd.Env = append(os.Environ(), "POLICY_ALIAS_CHILD=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	policy.ToolAliases = map[string]string{"ask": "answer", "old_escalate": "escalate", "old_scrape": "web_scrape"}
	files := fixtureTree(t)
	p := string(files["policy.yaml"])
	p = strings.Replace(p, "      escalate: {}\n", "      old_escalate: {}\n", 1)
	p = strings.Replace(p, "      web_scrape: {max_requests: 30, max_eur: 0.20}\n", "      old_scrape: {max_requests: 30, max_eur: 0.20}\n", 1)
	p += "chat:\n  confirm: [ask]\n  tools:\n    old_scrape: {max_requests: 5, max_eur: 1}\n"
	files["policy.yaml"] = []byte(p)
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range tree.Document.Classes {
		if _, ok := c.Tools["old_escalate"]; ok {
			t.Fatalf("class %s still lists old_escalate", name)
		}
	}
	if _, ok := tree.Document.Classes["coder"].Tools["escalate"]; !ok {
		t.Fatalf("coder tools = %v, want escalate", tree.Document.Classes["coder"].Tools)
	}
	if _, ok := tree.Document.Classes["coder"].Tools["web_scrape"]; !ok {
		t.Fatalf("coder tools = %v, want web_scrape", tree.Document.Classes["coder"].Tools)
	}
	if got := tree.Document.Chat.Confirm; !slices.Equal(got, []string{"answer"}) {
		t.Fatalf("chat.confirm = %v, want [answer]", got)
	}
	if _, ok := tree.Document.Chat.Tools["web_scrape"]; !ok || len(tree.Document.Chat.Tools) != 1 {
		t.Fatalf("chat.tools = %v, want web_scrape only", tree.Document.Chat.Tools)
	}
}
