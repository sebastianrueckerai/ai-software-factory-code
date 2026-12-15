package forge_test

import (
	"errors"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

func TestDeleteBranchRefusesTheDefaultBranch(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a": "1"})
	if err := c.DeleteBranch(t.Context(), "sf", "r", "main"); !errors.Is(err, kube.ErrRefused) {
		t.Errorf("err = %v, want ErrRefused", err)
	}
	if f.Branch("sf/r", "main") == "" {
		t.Error("main is gone")
	}
}
