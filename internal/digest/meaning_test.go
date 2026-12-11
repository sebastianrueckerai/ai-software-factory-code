package digest_test

import (
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"slices"
	"testing"
)

func TestStatusMeaning(t *testing.T) {
	tests := []struct {
		status, want string
	}{
		{"queued", "waits for a free work slot, in filing order"},
		{"waiting-deps", "waits for the cards it depends on"},
		{"running", "runs an agent session"},
		{"closing", "is being closed"},
		{"in-review", "passes the gates after its session"},
		{"merged", "is merged; done when the chain runs its change live"},
		{"waiting-agent", "waits for the factory agent's judgment before a human is asked"},
		{"waiting-human", "waits on a human: an answer, an approval or a decision"},
		{"waiting-image", "waits for its sandbox image to be built and pinned"},
		{"waiting-poster", "waits on its poster's information"},
		{"done", "is done"},
		{"failed", "has failed"},
		{"closed", "was closed"},
		{"backlog", "is in an unknown state"},
		{"bogus", "is in an unknown state"},
	}
	for _, tt := range tests {
		if got := factoryd.StatusMeaning(tt.status); got != tt.want {
			t.Errorf("StatusMeaning(%q) = %q, want %q", tt.status, got, tt.want)
		}
	}
	var listed []string
	for _, tt := range tests[:13] {
		listed = append(listed, tt.status)
	}
	if !slices.Equal(factoryd.Statuses, listed) {
		t.Errorf("Statuses = %v, want %v", factoryd.Statuses, listed)
	}
}

func TestGateMeaning(t *testing.T) {
	tests := []struct {
		gate, want string
	}{
		{factoryd.GateIntake, "the issue becomes a card"},
		{factoryd.GateSession, "an agent works in a sandbox"},
		{factoryd.GateChecks, "the pull request's CI"},
		{factoryd.GatePolicy, "risk class from the changed paths and lines"},
		{factoryd.GateMigration, "schema migrations flagged for review"},
		{factoryd.GateReproduction, "the issue's reproduction command against the fix"},
		{factoryd.GateReview, "a model reviews the diff"},
		{factoryd.GateAudit, "a model audits the diff for security"},
		{factoryd.GateApproval, "a human approves the merge"},
		{factoryd.GateMerge, "factory-merge merges"},
		{factoryd.GateHuman, "a human decides"},
		{factoryd.GateCommissioning, "a server is commissioned"},
		{factoryd.GateScreening, "a model screens an outsider's issue"},
		{factoryd.GateDependencies, "waits for the cards it depends on"},
		{factoryd.GateMergeQueue, "waits for its turn to merge"},
		{factoryd.GateProvider, "waits on the model provider"},
		{factoryd.GateTrack, "a model decides the track of a card its filer filed with no track"},
	}
	for _, tt := range tests {
		if got := factoryd.GateMeaning(tt.gate); got != tt.want {
			t.Errorf("GateMeaning(%q) = %q, want %q", tt.gate, got, tt.want)
		}
	}
}
