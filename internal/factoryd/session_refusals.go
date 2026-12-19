package factoryd

import (
	"context"
	"log"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// recordRefusals stores the structure rules' refusals a card met. A failure
// is logged and never ends the work that met them.
func recordRefusals(ctx context.Context, h *codehealth.Store, t kernel.Task, source, commit string, refusals []codehealth.StructureRefusal) {
	if h == nil || len(refusals) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := h.AddRefusals(ctx, t.ID, t.Repository, source, commit, time.Now(), refusals); err != nil {
		log.Printf("task %s: record %s refusals: %v", t.ID, source, err)
	}
}
