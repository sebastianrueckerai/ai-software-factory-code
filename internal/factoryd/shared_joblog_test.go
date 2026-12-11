package factoryd

import "strings"

// jobStepsOf is a job's steps at attempt as Forgejo lists them: "Set up job",
// the named steps with their status in order, and "Complete job" with the
// job's own status.
func jobStepsOf(attempt int64, steps ...[2]string) jobStepsReply {
	out := jobStepsReply{Attempt: attempt, Steps: []ActionStep{{Number: 0, Name: "Set up job", Status: "success"}}}
	for i, s := range steps {
		out.Steps = append(out.Steps, ActionStep{Number: int64(i + 1), Name: s[0], Status: s[1]})
	}
	out.Steps = append(out.Steps, ActionStep{Number: int64(len(steps) + 1), Name: "Complete job", Status: "failure"})
	return out
}

// stamped is lines as Forgejo stores a log: each with its timestamp.
func stamped(lines ...string) string {
	var b strings.Builder
	for _, l := range lines {
		b.WriteString("2026-12-04T01:00:00.0000000Z " + l + "\n")
	}
	return b.String()
}
