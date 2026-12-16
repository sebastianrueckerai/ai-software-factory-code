package factoryd

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// What a verdict on a finding stands on, at the check-in's gate moment
// and at rung 1: the model cites one kind of evidence, code reads it at
// the call, and the verdict keeps the text code read. The verdicts are
// confirmed, dropped and remarked. A drop takes the finding out of the
// way, so it needs its evidence and its why. A remark is a note on a
// finding that still stands: it needs its why, carries no evidence, and
// unblocks nothing.

// The kinds of evidence a verdict cites.
const (
	// EvidenceLine is a line of a file at a ref.
	EvidenceLine = "line"
	// EvidenceAbsent is a path the ref lacks.
	EvidenceAbsent = "absent"
	// EvidenceTextAbsent is a text that grep finds in no file at a ref.
	EvidenceTextAbsent = "text_absent"
	// EvidenceRecord is a line of the session's record by its number.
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
	EvidenceRecord:     {"record"},
	EvidenceStep:       {"step"},
	EvidenceCheck:      {"check"},
}

// evidenceKindsText names every kind of evidence with the fields it
// reads, for a refusal.
const evidenceKindsText = "The kinds of evidence: `line` is a line of a file at a ref, with `path`, `line` and `ref`. " +
	"`absent` is a path the ref lacks, with `path` and `ref`. " +
	"`text_absent` is a text that `grep` finds in no file at a ref, with `text`, `ref` and `path` for one file. " +
	"`record` is a line of the session's record by the number `transcript_read` shows, with `record`. " +
	"`step` is a step of the card by the number `card_step` shows, with `step`. " +
	"`check` is a check's result at the head by the name a failed check's finding quotes, with `check`."

// evidenceVerbs say, per kind, what an evidence code cannot read fails
// to do.
var evidenceVerbs = map[string]string{
	EvidenceLine:       "cites no line that the ref holds",
	EvidenceAbsent:     "names a path the ref holds",
	EvidenceTextAbsent: "names a text that a line holds",
	EvidenceRecord:     "cites no line that the record holds",
	EvidenceStep:       "cites no step that the card holds",
	EvidenceCheck:      "cites no check that the head holds",
}

// CheckEvidence is what a verdict stands on, as the model cites it: one
// kind, and the fields that kind reads.
type CheckEvidence struct {
	Kind   string `json:"kind" enum:"line,absent,text_absent,record,step,check" desc:"what the evidence is. line: a line of a file at a ref. absent: a path the ref lacks. text_absent: a text that no line holds at a ref. record: a line of the session's record. step: a step of the card. check: a check's result at the head."`
	Path   string `json:"path,omitempty" desc:"line and absent: the file's path in the repository. text_absent: the one file to search, or nothing for every file."`
	Line   int    `json:"line,omitempty" desc:"line: the line's number in the file, from 1"`
	Ref    string `json:"ref,omitempty" enum:"head,main" desc:"line, absent and text_absent: the commit read, head or main"`
	Text   string `json:"text,omitempty" desc:"text_absent: the text, a fixed string as a whole word"`
	Record int    `json:"record,omitempty" desc:"record: the line's number in the session's record, as transcript_read shows it, from 1"`
	Step   int    `json:"step,omitempty" desc:"step: the step's number, as card_step shows it, from 1"`
	Check  string `json:"check,omitempty" desc:"check: the check's name, as a failed check's finding quotes it"`
	// raw is an evidence that is not one object, as the model wrote it
	raw string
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
			e.raw = textutil.Truncate(string(b), 200)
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

// zero is whether no field of e is set.
func (e CheckEvidence) zero() bool {
	return e == CheckEvidence{} && e.raw == ""
}

// fault is the fault of e's shape, "" for none: one known kind with the
// fields it reads whole, and no field of another kind.
func (e CheckEvidence) fault() string {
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
		if e.Record < 1 {
			return fmt.Sprintf("`evidence` names `record` %d. A line of the record starts at 1.", e.Record)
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
	evidenceLineTool       = "evidence_line"
	evidenceAbsentTool     = "evidence_absent"
	evidenceTextAbsentTool = "evidence_text_absent"
	evidenceRecordTool     = "evidence_record"
	evidenceStepTool       = "evidence_step"
	evidenceCheckTool      = "evidence_check"
	// evidencePathsTool reads the paths the card's change touches, main
	// against the head, for the check of a hand_up's reason kind.
	evidencePathsTool = "evidence_paths"
)

// tool is the read of e's kind on the conversation's tools, with its
// arguments as code passes them.
func (e CheckEvidence) tool() (string, map[string]any) {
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
	case EvidenceStep:
		args = map[string]any{"step": float64(e.Step)}
	case EvidenceCheck:
		args = map[string]any{"check": e.Check}
	}
	return evidenceReads[e.Kind], args
}

// evidenceReads are the reads by kind.
var evidenceReads = map[string]string{
	EvidenceLine: evidenceLineTool, EvidenceAbsent: evidenceAbsentTool, EvidenceTextAbsent: evidenceTextAbsentTool,
	EvidenceRecord: evidenceRecordTool, EvidenceStep: evidenceStepTool, EvidenceCheck: evidenceCheckTool,
}

// evidenceCap bounds the text of an evidence a verdict keeps, in bytes.
const evidenceCap = 2000

// citeVerdict reads the evidence of one dropped verdict on the
// conversation's tools and keeps the text code read. Only a drop's
// evidence is read: a confirm and a remark need none. Evidence code
// cannot read refuses the answer, naming the finding and the fault, and
// naming the kinds of evidence there are.
func citeVerdict(ctx context.Context, tools podTools, scrub func(string) string, whose string, v *verdictCitation) error {
	if v.Verdict != CheckDropped {
		return nil
	}
	name, args := v.Evidence.tool()
	out, _, err := tools.Tool(ctx, name, args)
	if err != nil {
		return fmt.Errorf("%s: `evidence` %s (%v). Cite evidence that a tool showed you. %s", whose, evidenceVerbs[v.Evidence.Kind], err, evidenceKindsText)
	}
	v.cited = textutil.Truncate(scrub(out), evidenceCap)
	return nil
}

// verdictCitation is one finding's verdict as a model answers it, at the
// check-in's gate moment and at rung 1: the verdict, the evidence a
// dropped verdict stands on, and its why.
type verdictCitation struct {
	Verdict  string        `json:"verdict" desc:"confirmed: the finding is real and must be fixed. dropped: the evidence takes the finding out of the way, so give evidence and why. remark: a note on a finding that still stands, so give why and no evidence. The finding stays the next session's work."`
	Evidence CheckEvidence `json:"evidence,omitempty" desc:"what a dropped verdict stands on, one kind whole. Code reads it at the call and keeps what it read. A confirmed verdict and a remark carry none."`
	Why      string        `json:"why,omitempty" desc:"one sentence. dropped: how the evidence takes the finding out of the way. remark: the note on the finding."`
	// cited is the evidence as code read it at the call
	cited string
}

// verdictFault is the fault of a finding's verdict, "" for none: a drop
// needs its evidence whole and its why, a remark its why and no
// evidence, and a confirm carries neither.
func verdictFault(v *verdictCitation) string {
	switch v.Verdict {
	case CheckDropped:
		if v.Evidence.zero() {
			return "a dropped verdict needs its `evidence`. " + evidenceKindsText
		}
		if fault := v.Evidence.fault(); fault != "" {
			return fault + " " + evidenceKindsText
		}
		if !brief.WhyLine(v.Why) {
			return "a dropped verdict needs its `why`: one sentence that says how the evidence takes the finding out of the way."
		}
	case CheckRemark:
		if !v.Evidence.zero() {
			return "a remark is a note on a finding that still stands: it carries its `why` and no `evidence`."
		}
		if !brief.WhyLine(v.Why) {
			return "a remark needs its `why`: one sentence of note on the finding."
		}
	default:
		v.Evidence, v.Why = CheckEvidence{}, ""
	}
	return ""
}

// recordLines is a session's record as transcript_read and
// transcript_search show it: each line by its number, from 1.
func recordLines(record []byte) []string {
	lines := strings.Split(strings.TrimSuffix(string(record), "\n"), "\n")
	if len(lines) == 1 && lines[0] == "" {
		return nil
	}
	for i, l := range lines {
		lines[i] = strconv.Itoa(i+1) + " " + l
	}
	return lines
}

// recordLine is line n of a session's record, as transcript_read shows
// it, by its number from 1.
func recordLine(record []byte, n int) (string, error) {
	shown := recordLines(record)
	if n < 1 || n > len(shown) {
		return "", fmt.Errorf("the session's record holds %d lines, not %d", len(shown), n)
	}
	return strings.TrimPrefix(shown[n-1], strconv.Itoa(n)+" "), nil
}

// recordEvidence is line n of a session's record as a verdict keeps it: a
// command's line with its command, its exit and the tail of its output,
// any other line as the record shows it.
func recordEvidence(n int, line string) string {
	var ev harness.Event
	if json.Unmarshal([]byte(line), &ev) == nil && ev.Kind == harness.EventCommand {
		command, _ := ev.Detail["command"].(string)
		exit, recorded := ev.Detail["exit"]
		code := "not recorded"
		if recorded {
			code = fmt.Sprint(exit)
		}
		output, _ := ev.Detail["output"].(string)
		return fmt.Sprintf("record %d: $ %s\n(exit %s)\n%s", n, textutil.Truncate(command, evidenceOutputCap), code, textutil.Tail(strings.TrimSpace(output), evidenceOutputCap))
	}
	return fmt.Sprintf("record %d: %s", n, line)
}

// evidenceOutputCap bounds the tail of a command's output a verdict
// keeps, and the command itself.
const evidenceOutputCap = 600
