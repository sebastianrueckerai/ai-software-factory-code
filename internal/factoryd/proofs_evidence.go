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
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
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

// ChangedPathsAt are the paths that differ between the merge base of
// base and head and head, a rename under both its names.
func ChangedPathsAt(ctx context.Context, git GitEvidence, base, head string) ([]string, error) {
	out, _, err := git(ctx, "diff", "--name-only", "--no-renames", base+"..."+head)
	if err != nil {
		return nil, fmt.Errorf("git diff %s...%s: %w", base, head, err)
	}
	var paths []string
	for _, p := range strings.Split(strings.TrimSpace(out), "\n") {
		if p = strings.TrimSpace(p); p != "" {
			paths = append(paths, p)
		}
	}
	return paths, nil
}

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
		if !whyLine(v.Why) {
			return "a dropped verdict needs its `why`: one sentence that says how the evidence takes the finding out of the way."
		}
	case CheckRemark:
		if !v.Evidence.zero() {
			return "a remark is a note on a finding that still stands: it carries its `why` and no `evidence`."
		}
		if !whyLine(v.Why) {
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

// checkEvidence is the result of the check named name at the card's head,
// as a verdict keeps it: its state and its description under the head's
// commit. A head that holds no check of that name is refused, naming the
// checks the head holds.
func (r *proofs) checkEvidence(ctx context.Context, t kernel.Task, head, name string) (string, error) {
	repo, err := kernel.SplitRepo(t.Repository)
	if err != nil {
		return "", err
	}
	cs, err := r.forgejo.CombinedStatus(ctx, repo.Owner, repo.Name, head)
	if err != nil {
		return "", err
	}
	var held []string
	for _, s := range cs.Statuses {
		held = append(held, s.Context)
		if strings.EqualFold(strings.TrimSpace(s.Context), strings.TrimSpace(name)) {
			line := fmt.Sprintf("check %q at %s: %s", s.Context, textutil.ShortSHA(head), s.State)
			if s.Description != "" {
				line += ", " + strings.TrimSuffix(s.Description, ".")
			}
			return line, nil
		}
	}
	return "", fmt.Errorf("the head %s holds no check named %q; its checks are %s", textutil.ShortSHA(head), name, textutil.AndList(held))
}

// EvidenceRef is a ref of a clone as the reads of a verdict's file
// evidence name it: head or main, with its commit.
type EvidenceRef struct {
	Name, Sha string
}

func (r EvidenceRef) at() string { return r.Name + " " + r.Sha[:min(len(r.Sha), 7)] }

// GitEvidence runs git in one clone for the reads of a verdict's file
// evidence: the output, cut at the runner's cap, the exit status (1 of
// grep and ls-tree is no match), and the error of a run that failed
// otherwise.
type GitEvidence func(ctx context.Context, args ...string) (out string, exit int, err error)

// EvidenceFileCap bounds the file a verdict's line is read from, in
// bytes: the worker reads the pod's clone by the same rule.
const EvidenceFileCap = 1 << 20

// EvidenceLineAt is line n of the file at path at ref, as grep prints a
// line under the ref's commit. A path the ref lacks, a file past
// EvidenceFileCap and a line past the file's end are refused, and the
// line comes back cut at checkinOutputCap.
func EvidenceLineAt(ctx context.Context, git GitEvidence, p string, n int, ref EvidenceRef) (string, bool, error) {
	object := ref.Sha + ":" + p
	kind, _, err := git(ctx, "cat-file", "-t", object)
	if err != nil || strings.TrimSpace(kind) != "blob" {
		return "", false, fmt.Errorf("%s is no file at %s", p, ref.at())
	}
	size, _, err := git(ctx, "cat-file", "-s", object)
	if err != nil {
		return "", false, fmt.Errorf("read the size of %s at %s: %w", p, ref.at(), err)
	}
	if bytes, err := strconv.Atoi(strings.TrimSpace(size)); err != nil {
		return "", false, fmt.Errorf("read the size of %s at %s: %q is no size", p, ref.at(), size)
	} else if bytes > EvidenceFileCap {
		return "", false, fmt.Errorf("%s is %d bytes at %s, more than the %d bytes a cited line's file may hold: cite a line of a smaller file", p, bytes, ref.at(), EvidenceFileCap)
	}
	blob, _, err := git(ctx, "cat-file", "-p", object)
	if err != nil {
		return "", false, fmt.Errorf("read %s at %s: %w", p, ref.at(), err)
	}
	if !utf8.ValidString(blob) || strings.ContainsRune(blob, 0) {
		return "", false, fmt.Errorf("%s is a binary file at %s: cite a line of a text file", p, ref.at())
	}
	lines := strings.Split(strings.TrimSuffix(blob, "\n"), "\n")
	if n > len(lines) {
		return "", false, fmt.Errorf("%s has %d lines at %s, not %d", p, len(lines), ref.at(), n)
	}
	line, cut := cutToolOutput(lines[n-1])
	return fmt.Sprintf("%s:%d at %s: %s", p, n, ref.at(), line), cut, nil
}

// EvidenceAbsentAt is path absent at ref. A path the ref holds is
// refused, with what the ref holds there.
func EvidenceAbsentAt(ctx context.Context, git GitEvidence, p string, ref EvidenceRef) (string, error) {
	out, _, err := git(ctx, "ls-tree", ref.Sha, "--", ":(literal)"+p)
	if err != nil {
		return "", fmt.Errorf("read the tree at %s: %w", ref.at(), err)
	}
	if entry := strings.TrimSpace(strings.SplitN(out, "\n", 2)[0]); entry != "" {
		hold := "a file"
		if strings.HasPrefix(entry, "040000") || strings.Contains(entry, " tree ") {
			hold = "a directory"
		}
		return "", fmt.Errorf("%s is at %s: %s", p, ref.at(), hold)
	}
	return fmt.Sprintf("%s is absent at %s", p, ref.at()), nil
}

// EvidenceTextAbsentAt is text in no file at ref, as the grep tool
// searches: a fixed string as a whole word, in the file at path or in
// every file with no path. A line that holds it is refused, naming the
// first file's first line.
func EvidenceTextAbsentAt(ctx context.Context, git GitEvidence, p, text string, ref EvidenceRef) (string, error) {
	files := []string{"grep", "-l", "-w", "-F", "-I", "--no-color", "-e", text, ref.Sha, "--"}
	if p != "" {
		files = append(files, ":(literal)"+p)
	}
	out, exit, err := git(ctx, files...)
	if err != nil && exit != 1 {
		return "", fmt.Errorf("grep the tree at %s: %w", ref.at(), err)
	}
	if exit == 1 {
		where := "the tree"
		if p != "" {
			where = p
		}
		return fmt.Sprintf("no line of %s at %s holds %q as a whole word", where, ref.at(), text), nil
	}
	file := strings.TrimSpace(strings.SplitN(out, "\n", 2)[0])
	if p != "" {
		return "", fmt.Errorf("a line of %s at %s holds %q", p, ref.at(), text)
	}
	// "<sha>:<path>" names the file; its first line names where the text is
	_, file, _ = strings.Cut(file, ":")
	hit, _, err := git(ctx, "grep", "-n", "-w", "-F", "-I", "--no-color", "-e", text, ref.Sha, "--", ":(literal)"+file)
	if err != nil {
		return "", fmt.Errorf("a line of %s at %s holds %q", file, ref.at(), text)
	}
	hit = strings.SplitN(strings.TrimPrefix(hit, ref.Sha+":"), "\n", 2)[0]
	return "", fmt.Errorf("a line at %s holds %q: %s", ref.at(), text, textutil.Truncate(strings.TrimSpace(hit), 300))
}
