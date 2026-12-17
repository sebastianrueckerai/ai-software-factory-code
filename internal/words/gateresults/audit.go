package gateresults

// The audit's verdicts.
const (
	AuditClear    = "clear"
	AuditFindings = "findings"
)

// AuditResult is the security audit's verdict on a pull request's head:
// clear, or findings for the human card. Skipped says why the project's
// pull requests are not audited; then there is no verdict.
type AuditResult struct {
	Verdict    string         `json:"verdict,omitempty"`
	Findings   []AuditFinding `json:"findings,omitempty"`
	Model      string         `json:"model,omitempty"`
	Deployment string         `json:"deployment,omitempty"`
	// Thinking is "low" when a part's answer came from the call once
	// more at low thinking depth (SupervisorModel.Chat); "" at the
	// model's own.
	Thinking string `json:"thinking,omitempty"`
	Skipped  string `json:"skipped,omitempty"`
	// MovedTo is the head the pull request held instead of the audited
	// commit, when the audit did not run for it
	MovedTo string `json:"moved_to,omitempty"`
	// Confirmed are the findings a person confirmed (audit confirm),
	// keyed by the finding's text, each with who, why and when.
	// The verdict settles past them; the audit model neither sees nor
	// answers them.
	Confirmed map[string]Adjudication `json:"confirmed,omitempty"`
	// Covered are the findings of this head a confirmation covered, each
	// as recorded; its text keys the confirmation in Confirmed.
	Covered []AuditFinding `json:"covered,omitempty"`
}

// AuditFinding is one checklist item a change touches; Line is in the new
// file, 0 for none.
type AuditFinding struct {
	Item string `json:"item"`
	File string `json:"file,omitempty"`
	Line int    `json:"line,omitempty"`
	Why  string `json:"why"`
}

// Text is the finding's identity a person's confirmation names: its item,
// at its file where it names one. The model's line drifts between runs and
// its why is its wording, so neither is part of it: a confirmation covers
// its item in its file on every head of the task.
func (f AuditFinding) Text() string {
	if f.File == "" {
		return f.Item
	}
	return f.Item + " at " + f.File
}

const (
	AuditNoVerdict     = "the audit gave no verdict"
	AuditNotSwitchedOn = "the project does not switch the audit on"
)
