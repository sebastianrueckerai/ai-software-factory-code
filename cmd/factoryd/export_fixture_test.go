package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc/capture"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
)

// An error that carries a connection string or a bearer value reaches the
// human's terminal masked.
func TestExportFixtureScrubsItsErrors(t *testing.T) {
	var out, errOut bytes.Buffer
	code := runExportFixture(context.Background(), []string{"sf/r", "7"}, &out, &errOut, redact.New(), func(context.Context) (*capture.FixtureExporter, func(), error) {
		return nil, nil, errors.New("open store: dial postgres://factory:hunter2pw@db.internal:5432/f failed; Authorization: Bearer abc123def456")
	})
	if code != 1 || !strings.Contains(errOut.String(), "open store") {
		t.Fatalf("exit %d, stderr %q; want exit 1 naming the failure", code, errOut.String())
	}
	for _, leak := range []string{"hunter2pw", "factory:", "abc123def456"} {
		if strings.Contains(errOut.String(), leak) {
			t.Errorf("stderr holds %q: %q", leak, errOut.String())
		}
	}
}

// The daemon's scrubber and the export's are built from one list: every
// credential any file of the command loads by name is on it, and a lenient
// load registers what is set.
func TestEveryLoadedSecretIsOnTheDaemonList(t *testing.T) {
	listed := map[string]bool{}
	for _, s := range daemonSecrets {
		listed[s.name] = true
	}
	loads := regexp.MustCompile(`(?:mustSecret|optionalSecret)\("([A-Z0-9_]+)"\)`)
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".go") || strings.HasSuffix(f.Name(), "_test.go") {
			continue
		}
		src, err := os.ReadFile(f.Name())
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range loads.FindAllStringSubmatch(string(src), -1) {
			if !listed[m[1]] {
				t.Errorf("%s loads %s, which is not in daemonSecrets: the export's scrubber would not know it", f.Name(), m[1])
			}
		}
	}
	t.Setenv("INTAKE_TOKEN", "intake-value-one")
	before := len(bootSecrets)
	got := loadSecrets(false)
	if got["INTAKE_TOKEN"] != "intake-value-one" || !slices.Contains(bootSecrets[before:], "intake-value-one") {
		t.Fatalf("a lenient load = %v, registered %v; want the set value loaded and registered", got["INTAKE_TOKEN"], bootSecrets[before:])
	}
}

// rulingCitation is the pattern the pre-commit hook refuses.
var rulingCitation = regexp.MustCompile(`[Rr]ulings?\s*R?[0-9]`)

// A committed fixture holds no host the daemon is configured with, written
// plain or with its separators escaped for a regular expression, no path of
// the ledger and no ruling cited by its number.
func TestCommittedFixturesHoldNoDaemonHostAndNoLedgerPath(t *testing.T) {
	files, err := filepath.Glob("../../internal/factoryd/testdata/fixtures/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("fixtures = %v, %v", files, err)
	}
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		body := strings.ToLower(string(raw))
		plain := strings.NewReplacer(`\`, "", "[.]", ".").Replace(body)
		for _, host := range daemonHosts() {
			if strings.Contains(plain, strings.ToLower(host)) {
				t.Errorf("%s holds the daemon host %s", filepath.Base(file), host)
			}
		}
		if strings.Contains(body, "."+"superpowers") {
			t.Errorf("%s holds a ledger path", filepath.Base(file))
		}
		if rulingCitation.MatchString(string(raw)) {
			t.Errorf("%s cites a ruling by its number", filepath.Base(file))
		}
	}
}
