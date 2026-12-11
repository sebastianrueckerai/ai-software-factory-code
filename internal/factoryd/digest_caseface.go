package factoryd

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"
)

// Face is one case as the board shows it: the ask, why, the story, the
// agent's view, the suggestion with the one who made it and its grounds,
// the answers, the suggested one named in Preselected with the args its
// proposal names, and the findings the ask and the story count. Money is
// what the card spent in how many sessions, on an edited face. Act is the exact command or press a
// human does outside the factory, "" for none. Moments are the instants
// its texts name, each in its UTC words. Edited marks a face the card
// editor wrote: Ask is its headline, Summary and Detail its levels below,
// each offer's Effect its sentence, no why line stands, and the story
// holds only the texts quoted under their writer.
type Face struct {
	Ask, Money, Why, Info, Recommendation, Source, Act string
	Summary, Detail                                    string
	Edited                                             bool
	Story                                              Story
	Offers                                             []AskOffer
	Preselected                                        string
	PreselectedArgs                                    map[string]any
	Findings                                           []string
	Moments                                            Moments
}

// A Moment is an instant a text names: the text says it in its Words, in
// UTC, which every reader takes as they are, and a screen shows it in the
// reader's own zone.
type Moment struct {
	At     time.Time `json:"at"`
	Layout string    `json:"layout"`
}

// The layouts of a Moment, in Go's reference time, without the zone its
// words add; an RFC 3339 stamp names UTC by its Z.
const (
	LayoutWords   = "2 January at 15:04"
	LayoutClock   = "15:04"
	LayoutDay     = "2 Jan 15:04"
	LayoutStamp   = "2006-01-02 15:04"
	LayoutRFC3339 = time.RFC3339
)

// Words is m as a text says it: "16 November at 05:12 UTC", or
// "2026-11-16T05:12:00Z".
func (m Moment) Words() string {
	if m.Layout == LayoutRFC3339 {
		return m.At.UTC().Format(time.RFC3339)
	}
	return m.At.UTC().Format(m.Layout) + " UTC"
}

// Moments are the instants of a text, each beside its words.
type Moments []Moment

// Say is t in layout as a text says it (Moment.Words), kept in m once per
// words: a screen shows the same words as one moment.
func (m *Moments) Say(t time.Time, layout string) string {
	at := Moment{At: t.UTC(), Layout: layout}
	if !slices.ContainsFunc(*m, func(x Moment) bool { return x.Words() == at.Words() }) {
		*m = append(*m, at)
	}
	return at.Words()
}

// In are the moments of m whose words text says.
func (m Moments) In(text string) Moments {
	var out Moments
	for _, x := range m {
		if strings.Contains(text, x.Words()) {
			out = append(out, x)
		}
	}
	return out
}

// momentsJSON is m as a column stores it: NULL for none.
func momentsJSON(m Moments) any {
	if len(m) == 0 {
		return nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil
	}
	return b
}

// MomentsOf are the moments a row stores under its key "moments", none for
// a row that stores none or a malformed one.
func MomentsOf(row map[string]any) Moments {
	var m Moments
	if b, err := json.Marshal(row["moments"]); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}

// CaseAsk is the newest question_asked of a case: when it was asked and
// its detail, which holds the face the register wrote and the agent's view,
// and the project agent's newest analysis since the case opened.
type CaseAsk struct {
	At       time.Time
	Detail   map[string]any
	Analysis string
}

// CaseFace is case c's face on card t: the face its newest ask stored, or
// for a case no ask stored one, the register's on the case's own facts,
// with the card editor's edit of that ask over it (withEdit).
func CaseFace(c Case, t Task, ask CaseAsk) Face {
	af, ok := storedFace(ask.Detail)
	if !ok {
		af = FaceOf(c, Facts{CaseFacts: FactsOf(c), Card: t, Recommend: RecommendationOf(ask.Detail)})
	}
	face := Face{Ask: af.Ask, Why: af.Why, Story: af.Story, Offers: offersOfAnswers(af.Answers), Preselected: af.Suggested, PreselectedArgs: af.SuggestedArgs,
		Source: af.SuggestedBy, Recommendation: af.Grounds, Findings: af.Findings, Moments: af.Moments}
	face.Info, _ = ask.Detail["info"].(string)
	face.Act, _ = ask.Detail["act"].(string)
	if ask.Analysis != "" {
		face.Info = strings.TrimSpace(face.Info + "\n\n" + Quoted(ask.Analysis))
	}
	spent := ""
	if _, ok := c.Facts["spent_eur"]; ok {
		spent = spentLine(Facts{CaseFacts: FactsOf(c), Card: t})
	}
	return withEdit(face, c.Edit, ask, spent)
}

// withEdit is face with edit e over it, when e is the edit of ask: the
// headline in the ask's place, the summary, the detail and each choice's
// effect sentence. The story keeps only the texts quoted under their
// writer, the info only the chat agent's analysis, since the edit states
// what code composed, and Money says what the card spent in how many
// sessions, when the case's facts hold its spend (spent).
// A face with no such edit stands as code composed it.
func withEdit(face Face, e *CardEdit, ask CaseAsk, spent string) Face {
	if e == nil || !e.AskAt.Equal(ask.At) {
		return face
	}
	face.Edited, face.Ask, face.Why, face.Summary, face.Detail, face.Money, face.Info = true, e.Headline, "", e.Summary, e.Detail, spent, ""
	if ask.Analysis != "" {
		face.Info = Quoted(ask.Analysis)
	}
	for _, l := range []*string{&face.Story.Planned, &face.Story.Happened, &face.Story.Left, &face.Story.View, &face.Story.Reason} {
		if _, _, quoted := QuotedLine(*l); !quoted {
			*l = ""
		}
	}
	face.Offers = slices.Clone(face.Offers)
	for i, o := range face.Offers {
		if effect, ok := e.Effects[o.Value]; ok {
			face.Offers[i].Effect = effect
		}
	}
	return face
}

// storedFace is the face an ask row's detail stores, false for a row the
// register wrote none on.
func storedFace(detail map[string]any) (AskFace, bool) {
	if _, ok := detail["story"]; !ok {
		return AskFace{}, false
	}
	var row struct {
		Ask, Why string
		Story    Story
		Offers   []AskOffer
		Findings []string
	}
	b, err := json.Marshal(detail)
	if err != nil || json.Unmarshal(b, &row) != nil {
		return AskFace{}, false
	}
	face := AskFace{Ask: row.Ask, Why: row.Why, Story: row.Story, Findings: row.Findings, Moments: MomentsOf(detail)}
	for _, o := range row.Offers {
		a, _ := AnswerOf(o.Value)
		a.Label, a.Effect = o.Label, o.Effect
		if a.Action == "" {
			a.Action = o.Value
		}
		face.Answers = append(face.Answers, a)
	}
	r := RecommendationOf(detail)
	face.Suggested, face.SuggestedBy, face.Grounds, face.SuggestedArgs = r.Action, r.By, shownGrounds(r.Grounds), r.Args
	return face, true
}

// AskOffers are the choices a human card's ask recorded: the offers that
// carry no effect line, as the card was filed, and the choices of a face
// stored on the row again (SetCaseFace), which carry their effect.
func AskOffers(detail map[string]any) []QuestionChoice {
	raw, ok := detail["offers"]
	if !ok {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var all []AskOffer
	if json.Unmarshal(b, &all) != nil {
		return nil
	}
	var out []QuestionChoice
	for _, o := range all {
		if v, stored := strings.CutPrefix(o.Value, choicePrefix); stored || o.Effect == "" {
			out = append(out, QuestionChoice{Value: v, Label: o.Label})
		}
	}
	return out
}

// CaseDesk is what a board read needs of one repository's cases: its live
// cases, oldest first, and the newest ask of each, read in two queries
// however many cards wait.
type CaseDesk struct {
	Cases []Case
	Asks  map[int64]CaseAsk
}

// CaseDesk reads repository's CaseDesk.
func (s *digestStore) CaseDesk(ctx context.Context, repository string) (CaseDesk, error) {
	var d CaseDesk
	var err error
	if d.Cases, err = s.OpenCasesIn(ctx, repository); err != nil {
		return d, err
	}
	if d.Asks, err = s.caseAsks(ctx, repository); err != nil {
		return d, err
	}
	return d, s.caseAnalyses(ctx, repository, d.Asks)
}

// caseAnalyses adds to asks the project agent's newest analysis of each
// live case of repository, one recorded on its card since the case opened
// that names the case by its id (AttachAnalysis).
func (s *digestStore) caseAnalyses(ctx context.Context, repository string, asks map[int64]CaseAsk) error {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT ON (c.id) c.id, e.detail
		FROM cases c JOIN events e ON e.task_id = c.task_id AND e.kind = $2 AND e.at >= c.opened_at
		AND e.detail->>'case_id' = c.id::text
		WHERE c.repository = $1 AND c.`+caseLive+` ORDER BY c.id, e.id DESC`, repository, EventAnalysisAttached)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return err
		}
		var detail map[string]any
		if err := json.Unmarshal(raw, &detail); err != nil {
			return err
		}
		a := asks[id]
		a.Analysis = analysisLine(detail)
		asks[id] = a
	}
	return rows.Err()
}

// analysisLine is an analysis_attached row's words as the card shows
// them: what the project agent found, and what it recommends.
func analysisLine(detail map[string]any) string {
	found, _ := detail["found"].(string)
	line := "The project agent found: " + strings.TrimSpace(found)
	if rec, _ := detail["recommendation"].(string); strings.TrimSpace(rec) != "" {
		line += "\n\nIt recommends: " + strings.TrimSpace(rec)
	}
	return line
}

// caseAsks are the newest question_asked of each live case of repository,
// by case id: every ask names the case it opened or went to.
func (s *digestStore) caseAsks(ctx context.Context, repository string) (map[int64]CaseAsk, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT ON (c.id) c.id, e.at, e.detail
		FROM cases c JOIN events e ON e.task_id = c.task_id AND e.kind = $2
		AND e.detail->>'case_id' = c.id::text
		WHERE c.repository = $1 AND c.`+caseLive+` ORDER BY c.id, e.id DESC`, repository, EventQuestionAsked)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	asks := map[int64]CaseAsk{}
	for rows.Next() {
		var id int64
		var a CaseAsk
		var detail []byte
		if err := rows.Scan(&id, &a.At, &detail); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(detail, &a.Detail); err != nil {
			return nil, err
		}
		asks[id] = a
	}
	return asks, rows.Err()
}

// questionOfAsk is the five-part question of a question_asked row's detail,
// nil for an ask whose face no template shaped.
func questionOfAsk(detail map[string]any) *HumanQuestion {
	ask, _ := detail["ask"].(string)
	if ask == "" {
		return nil
	}
	q := &HumanQuestion{Ask: ask, Choices: AskOffers(detail)}
	q.Why, _ = detail["why"].(string)
	q.Info, _ = detail["info"].(string)
	q.Recommendation, _ = detail["recommendation"].(string)
	q.Source, _ = detail["recommended_by"].(string)
	q.Happened, _ = detail["happened"].(string)
	q.Waits, _ = detail["waits"].(string)
	q.Check, _ = detail["check"].(string)
	q.Act, _ = detail["act"].(string)
	q.Moments = MomentsOf(detail)
	return q
}
