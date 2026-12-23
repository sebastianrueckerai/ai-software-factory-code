package answers

import (
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// The kinds of evidence a verdict cites.
const (
	// EvidenceLine is a line of a file at a ref.
	EvidenceLine = "line"
	// EvidenceAbsent is a path the ref lacks.
	EvidenceAbsent = "absent"
	// EvidenceTextAbsent is a text that grep finds in no file at a ref.
	EvidenceTextAbsent = "text_absent"
	// EvidenceRecord is a line of the session's record by its number, or
	// the first line where a tool or a command showed a text.
	EvidenceRecord = "record"
	// EvidenceStep is a step of the card by its number.
	EvidenceStep = "step"
	// EvidenceCheck is a check's result at the head by its name.
	EvidenceCheck = "check"
)

// evidenceKinds are the kinds of evidence, in the order a refusal names them.
var evidenceKinds = []string{EvidenceLine, EvidenceAbsent, EvidenceTextAbsent, EvidenceRecord, EvidenceStep, EvidenceCheck}

// evidenceFields are the fields each kind reads.
var evidenceFields = map[string][]string{
	EvidenceLine:       {"path", "line", "ref"},
	EvidenceAbsent:     {"path", "ref"},
	EvidenceTextAbsent: {"path", "text", "ref"},
	EvidenceRecord:     {"record", "text"},
	EvidenceStep:       {"step"},
	EvidenceCheck:      {"check"},
}

// CheckEvidence is what a verdict stands on, as the model cites it: one
// kind, and the fields that kind reads.
type CheckEvidence struct {
	Kind   string `json:"kind" enum:"line,absent,text_absent,record,step,check" desc:"what the evidence is. line: a line of a file at a ref. absent: a path the ref lacks. text_absent: a text that no line holds at a ref. record: a line of the session's record, by its number or by a text a tool or a command showed in it. step: a step of the card. check: a check's result at the head."`
	Path   string `json:"path,omitempty" desc:"line and absent: the file's path in the repository. text_absent: the one file to search, or nothing for every file."`
	Line   int    `json:"line,omitempty" desc:"line: the line's number in the file, from 1"`
	Ref    string `json:"ref,omitempty" enum:"head,main" desc:"line, absent and text_absent: the commit read, head or main"`
	Text   string `json:"text,omitempty" desc:"text_absent: the text, a fixed string as a whole word. record: a text a tool or a command showed in the line, exactly, in place of its number"`
	Record int    `json:"record,omitempty" desc:"record: the line's number in the session's record, as transcript_read shows it, from 1, or none with text"`
	Step   int    `json:"step,omitempty" desc:"step: the step's number, as card_step shows it, from 1"`
	Check  string `json:"check,omitempty" desc:"check: the check's name, as a failed check's finding quotes it"`
	// raw is an evidence that is not one object, as the model wrote it
	raw string
}

// RawEvidence is an evidence that is not one object, kept as the text
// the model wrote: its Fault names it.
func RawEvidence(text string) CheckEvidence {
	return CheckEvidence{raw: textutil.Truncate(text, 200)}
}

// UnmarshalJSON reads the evidence as the object it is, and keeps one
// that is not an object as its text: the fault names it, and a verdict
// that needs no evidence does not read it.
func (e *CheckEvidence) UnmarshalJSON(b []byte) error {
	type fields CheckEvidence
	var f fields
	if err := json.Unmarshal(b, &f); err != nil {
		*e = CheckEvidence{}
		if json.Valid(b) {
			*e = RawEvidence(string(b))
			return nil
		}
		return err
	}
	*e = CheckEvidence(f)
	return nil
}

// MarshalJSON writes the evidence as it came: an object's fields, or the
// text of one that is not an object, so a recorded answer round-trips.
func (e CheckEvidence) MarshalJSON() ([]byte, error) {
	if e.raw != "" {
		return json.Marshal(e.raw)
	}
	type fields CheckEvidence
	return json.Marshal(fields(e))
}

// Zero is whether no field of e is set.
func (e CheckEvidence) Zero() bool {
	return e == CheckEvidence{} && e.raw == ""
}

// Fault is the fault of e's shape, "" for none: one known kind with the
// fields it reads whole, and no field of another kind.
func (e CheckEvidence) Fault() string {
	if e.raw != "" {
		return "`evidence` is not one object with its `kind`: " + e.raw + "."
	}
	if !slices.Contains(evidenceKinds, e.Kind) {
		return fmt.Sprintf("`evidence` names the kind %q.", e.Kind)
	}
	set := map[string]bool{"path": e.Path != "", "line": e.Line != 0, "ref": e.Ref != "", "text": e.Text != "",
		"record": e.Record != 0, "step": e.Step != 0, "check": e.Check != ""}
	for _, f := range []string{"path", "line", "ref", "text", "record", "step", "check"} {
		if set[f] && !slices.Contains(evidenceFields[e.Kind], f) {
			return fmt.Sprintf("`evidence` of the kind %s names `%s`, which the kind does not read.", e.Kind, f)
		}
	}
	switch e.Kind {
	case EvidenceLine, EvidenceAbsent, EvidenceTextAbsent:
		if e.Ref != "head" && e.Ref != "main" {
			return fmt.Sprintf("`evidence` names `ref` %q. The ref is head or main.", e.Ref)
		}
	}
	switch e.Kind {
	case EvidenceLine, EvidenceAbsent:
		if strings.TrimSpace(e.Path) == "" {
			return "`evidence` names no `path`."
		}
		if !repositoryPath(e.Path) {
			return fmt.Sprintf("`evidence` names the `path` %q, which is no path inside the repository.", e.Path)
		}
	}
	switch e.Kind {
	case EvidenceLine:
		if e.Line < 1 {
			return fmt.Sprintf("`evidence` names `line` %d. A line number starts at 1.", e.Line)
		}
	case EvidenceTextAbsent:
		if strings.TrimSpace(e.Text) == "" {
			return "`evidence` names no `text`."
		}
	case EvidenceRecord:
		switch {
		case e.Record != 0 && e.Text != "":
			return "`evidence` of the kind record names both `record` and `text`. Name the line by one of them."
		case e.Text == "" && e.Record < 1:
			return fmt.Sprintf("`evidence` names `record` %d. A line of the record starts at 1, or name it by a `text` it holds.", e.Record)
		}
	case EvidenceStep:
		if e.Step < 1 {
			return fmt.Sprintf("`evidence` names `step` %d. A step's number starts at 1.", e.Step)
		}
	case EvidenceCheck:
		if strings.TrimSpace(e.Check) == "" {
			return "`evidence` names no `check`."
		}
	}
	return ""
}

// repositoryPath says whether path p is a path inside the repository, as
// the evidence reads name one: relative, clean, without whitespace at its
// ends and without control characters.
func repositoryPath(p string) bool {
	if p == "" || p != strings.TrimSpace(p) || strings.ContainsFunc(p, unicode.IsControl) || path.Clean(p) != p || p == "." ||
		strings.HasPrefix(p, "/") || p == ".." || strings.HasPrefix(p, "../") {
		return false
	}
	return true
}

// The reads of a verdict's evidence that code calls, and no model can:
// the file kinds in a clone of the card's repository (the pod's for the
// check-in, a checkout for rung 1), a line of the record, a step of the
// card and a check of the head, which factoryd reads.
const (
	EvidenceLineTool       = "evidence_line"
	EvidenceAbsentTool     = "evidence_absent"
	EvidenceTextAbsentTool = "evidence_text_absent"
	EvidenceRecordTool     = "evidence_record"
	EvidenceStepTool       = "evidence_step"
	EvidenceCheckTool      = "evidence_check"
	// EvidencePathsTool reads the paths the card's change touches, main
	// against the head, for the check of a hand_up's reason kind.
	EvidencePathsTool = "evidence_paths"
)

// Read is the read of e's kind on the conversation's tools, with its
// arguments as code passes them.
func (e CheckEvidence) Read() (string, map[string]any) {
	args := map[string]any{}
	switch e.Kind {
	case EvidenceLine:
		args = map[string]any{"path": e.Path, "line": strconv.Itoa(e.Line), "ref": e.Ref}
	case EvidenceAbsent:
		args = map[string]any{"path": e.Path, "ref": e.Ref}
	case EvidenceTextAbsent:
		args = map[string]any{"path": e.Path, "text": e.Text, "ref": e.Ref}
	case EvidenceRecord:
		args = map[string]any{"record": float64(e.Record)}
		if e.Text != "" {
			args = map[string]any{"text": e.Text}
		}
	case EvidenceStep:
		args = map[string]any{"step": float64(e.Step)}
	case EvidenceCheck:
		args = map[string]any{"check": e.Check}
	}
	return evidenceReads[e.Kind], args
}

// evidenceReads are the reads by kind.
var evidenceReads = map[string]string{
	EvidenceLine: EvidenceLineTool, EvidenceAbsent: EvidenceAbsentTool, EvidenceTextAbsent: EvidenceTextAbsentTool,
	EvidenceRecord: EvidenceRecordTool, EvidenceStep: EvidenceStepTool, EvidenceCheck: EvidenceCheckTool,
}
