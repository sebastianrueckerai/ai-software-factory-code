package cases

import "github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"

// StopAnswers ends a refusal that names a stop of kind on f with the
// answers that stop's face holds, by key: no reader of the refusal is left
// without its ways out. A rung's statement and its answer's parse list the
// answers their rung may take (forRung). "" when the list holds none. It is
// set in init because the action table's rows call it and it reads the
// table.
var StopAnswers func(kind casekinds.CaseKind, f CaseFacts) string
