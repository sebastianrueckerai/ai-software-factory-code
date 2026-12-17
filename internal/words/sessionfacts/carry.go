package sessionfacts

import "github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"

const CarryStopBytes = 200

// CarryState is what the next session is handed from a stopped one: the
// working state for its brief and, after a replan, the record files of
// its cards for the worker to write beside the brief.
type CarryState struct {
	Prior harness.PriorState
	Files []harness.RecordFile
}
