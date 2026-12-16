package upkeep

import "github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"

// Store is the part's store, the engine's PGStore with the part's own SQL:
// the routines' state rows, runs and merge counters and the imager's
// builds and pins.
type Store struct{ *factoryd.PGStore }
