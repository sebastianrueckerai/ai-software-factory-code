package codehealth_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
)

// A project's code_page setting only changes its page: the tool's detail for the project still lists the number.
func TestStatsDetailStillGivesAProjectNumberAPageMayHide(t *testing.T) {
	s := history(t)
	if err := s.AddNumbers(context.Background(), "sf/code", "c5", at(12, 15), []codehealth.Number{{Metric: "comment_ratio", Path: codehealth.ProjectPath, Value: 0.25, Unit: "share"}}); err != nil {
		t.Fatal(err)
	}
	v, err := stats(t, s, "sf/code", ".", true)
	if err != nil || !strings.Contains(v, "\ncomment_ratio: 0.25 share") {
		t.Errorf("detail %q, %v lacks comment_ratio", v, err)
	}
}
