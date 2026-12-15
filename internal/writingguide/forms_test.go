package writingguide_test

import (
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/writingguide"

	"os"
	"regexp"
	"strings"
	"testing"
)

// Each form is its file under forms/, trimmed; a name with no file is no
// form.
func TestForm(t *testing.T) {
	for _, name := range writingguide.FormNames {
		b, err := os.ReadFile("forms/" + name + ".md")
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := writingguide.Form(name); !ok || got != strings.TrimSpace(string(b)) {
			t.Errorf("writingguide.Form(%s) = %q, %v; want the file", name, got, ok)
		}
	}
	if _, ok := writingguide.Form("poem"); ok {
		t.Error("writingguide.Form(poem) exists")
	}
}

// No form sets a bound in characters: the door that refuses a text too
// long names the bound.
func TestFormsSetNoBound(t *testing.T) {
	count := regexp.MustCompile(`(?i)\b(?:at most|under|up to|no more than|within)\s+\d[\d,]*\s+(?:characters|runes|bytes|words)\b`)
	for _, name := range writingguide.FormNames {
		form, _ := writingguide.Form(name)
		if c := count.FindString(form); c != "" {
			t.Errorf("the %s form sets a bound, %q", name, c)
		}
	}
}
