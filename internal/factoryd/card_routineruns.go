package factoryd

import (
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// RoutineSource tells a card a routine's run filed, of either source.
func RoutineSource(source string) bool {
	return source == kernel.SourceRoutine || source == kernel.SourceBump
}
