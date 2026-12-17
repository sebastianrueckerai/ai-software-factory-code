package kernel

import "github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"

// AuthorStanding is the issue author's standing: telemetry for an
// alert card, writer for an author who could write the repository,
// outside otherwise, "" from before authors were kept — a fold of the
// row's Author, AuthorWriter and Source the session briefs read.
func AuthorStanding(t Task) string {
	switch {
	case t.Author == "":
		return ""
	case t.Source == SourceAlert:
		return harness.StandingTelemetry
	case t.AuthorWriter:
		return harness.StandingWriter
	}
	return harness.StandingOutside
}
