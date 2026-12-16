package capture

// A context fixture is one real card as the agent context map's captures
// read it: the card's own rows, texts and threads, scrubbed of tokens and
// masked of emails, standing in for live data the way a replay fixture
// does. It is loaded from a file the export-context command wrote.

import (
	"encoding/json"
	"os"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
)

// ContextFixture is one card's context as the whole-request captures build
// their requests from: the card, its brief, its session's facts, the
// issue's poster answers, the findings, the repository's AGENTS.md and
// map at the card's SHA, its last check-in with the session tail it
// judged, and its console thread.
type ContextFixture struct {
	Card       ContextCard           `json:"card"`
	Brief      factoryd.CardBrief    `json:"brief"`
	Facts      factoryd.SessionFacts `json:"facts"`
	PosterInfo []string              `json:"poster_info,omitempty"`
	Findings   []string              `json:"findings,omitempty"`
	AgentsMD   string                `json:"agents_md,omitempty"`
	Map        string                `json:"map,omitempty"`
	CheckIn    *ContextCheckIn       `json:"checkin,omitempty"`
	Thread     *ContextThread        `json:"thread,omitempty"`
}

// ContextCard is the card's own row as the captures read it: the task's
// identity, state and money, and who filed it.
type ContextCard struct {
	ID                   string   `json:"id"`
	Issue                int64    `json:"issue"`
	IssueURL             string   `json:"issue_url,omitempty"`
	Repository           string   `json:"repository"`
	SHA                  string   `json:"sha,omitempty"`
	Status               string   `json:"status"`
	Source               string   `json:"source,omitempty"`
	Author               string   `json:"author,omitempty"`
	AuthorWriter         bool     `json:"author_writer,omitempty"`
	Standing             string   `json:"standing,omitempty"`
	BudgetEUR            float64  `json:"budget_eur"`
	SpentEUR             float64  `json:"spent_eur"`
	Attempt              int      `json:"attempt,omitempty"`
	RequiredCapabilities []string `json:"required_capabilities,omitempty"`
}

// ContextCheckIn is the card's last check-in as the timeline keeps it,
// with the session tail it judged, cut as the check-in cuts it.
type ContextCheckIn struct {
	Moment        string `json:"moment"`
	Session       string `json:"session,omitempty"`
	ParentSession string `json:"parent_session,omitempty"`
	Detector      string `json:"detector,omitempty"`
	Trip          string `json:"trip,omitempty"`
	Decision      string `json:"decision"`
	ReasonKind    string `json:"reason_kind,omitempty"`
	Reason        string `json:"reason,omitempty"`
	Guidance      string `json:"guidance,omitempty"`
	Tail          string `json:"tail,omitempty"`
}

// ContextThread is the card's console thread: the login whose conversation
// it is and its number. Bound says the store bound it to the card; when it
// did not, the export fell back to the repository's thread that holds the
// most rows, and the whole-request file says so.
type ContextThread struct {
	Login        string                  `json:"login"`
	Conversation int64                   `json:"conversation"`
	Bound        bool                    `json:"bound"`
	Title        string                  `json:"title,omitempty"`
	Summary      string                  `json:"summary,omitempty"`
	Rows         []messenger.ChatMessage `json:"rows,omitempty"`
}

// LoadContextFixture reads one context fixture from its file.
func LoadContextFixture(path string) (ContextFixture, error) {
	b, err := os.ReadFile(path) // #nosec G304 -- the caller's own path, a fixture it exported
	if err != nil {
		return ContextFixture{}, err
	}
	var f ContextFixture
	if err := json.Unmarshal(b, &f); err != nil {
		return ContextFixture{}, err
	}
	return f, nil
}

// JSON is the fixture as the export writes it.
func (f ContextFixture) JSON() ([]byte, error) {
	return json.MarshalIndent(f, "", "  ")
}
