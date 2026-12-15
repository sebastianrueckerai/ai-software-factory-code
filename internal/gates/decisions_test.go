package gates_test

import (
	"errors"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func TestOnlyAPersonWaivesOrMeetsACriterion(t *testing.T) {
	r := g3Setup(t, "done")
	for _, by := range []string{kernel.ChatUser, kernel.FactoryDecider, kernel.CheckinDecider, ""} {
		if err := factoryd.DecideCriterion(t.Context(), r.pg, g3Plan, "c3", "waived", by, "out of scope"); !errors.Is(err, factoryd.ErrNotPerson) {
			t.Errorf("a waiver by %q: %v, want ErrNotPerson", by, err)
		}
		if err := factoryd.DecideCriterion(t.Context(), r.pg, g3Plan, "c2", "met", by, "it reads well"); !errors.Is(err, factoryd.ErrNotPerson) {
			t.Errorf("a met by %q: %v, want ErrNotPerson", by, err)
		}
	}
}
