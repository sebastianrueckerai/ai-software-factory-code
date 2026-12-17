package factoryd

import (
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// NewEventBus builds an empty bus.
func NewEventBus() *EventBus {
	return &EventBus{subs: map[string]map[chan kernel.Event]struct{}{}}
}
