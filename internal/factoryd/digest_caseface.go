package factoryd

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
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
	Offers                                             []cases.AskOffer
	Preselected                                        string
	PreselectedArgs                                    map[string]any
	Findings                                           []string
	Moments                                            kernel.Moments
}

// MomentsJSON is m as a column stores it: NULL for none.
func MomentsJSON(m kernel.Moments) any {
	if len(m) == 0 {
		return nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil
	}
	return b
}

// CaseFace is case c's face on card t: the face its newest ask stored, or
// for a case no ask stored one, the register's on the case's own facts,
// with the card editor's edit of that ask over it (withEdit).
func CaseFace(c cases.Case, t kernel.Task, ask cases.CaseAsk) Face {
	af, ok := storedFace(ask.Detail)
	if !ok {
		af = FaceOf(c, cases.Facts{CaseFacts: cases.FactsOf(c), Card: t, Recommend: RecommendationOf(ask.Detail)})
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
		spent = spentLine(cases.Facts{CaseFacts: cases.FactsOf(c), Card: t})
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
func withEdit(face Face, e *cases.CardEdit, ask cases.CaseAsk, spent string) Face {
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
		Offers   []cases.AskOffer
		Findings []string
	}
	b, err := json.Marshal(detail)
	if err != nil || json.Unmarshal(b, &row) != nil {
		return AskFace{}, false
	}
	face := AskFace{Ask: row.Ask, Why: row.Why, Story: row.Story, Findings: row.Findings, Moments: cases.MomentsOf(detail)}
	for _, o := range row.Offers {
		a, _ := cases.AnswerOf(o.Value)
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

// CaseDesk is what a board read needs of one repository's cases: its live
// cases, oldest first, and the newest ask of each, read in two queries
// however many cards wait.
type CaseDesk struct {
	Cases []cases.Case
	Asks  map[int64]cases.CaseAsk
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
func (s *digestStore) caseAnalyses(ctx context.Context, repository string, asks map[int64]cases.CaseAsk) error {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT ON (c.id) c.id, e.detail
		FROM cases c JOIN events e ON e.task_id = c.task_id AND e.kind = $2 AND e.at >= c.opened_at
		AND e.detail->>'case_id' = c.id::text
		WHERE c.repository = $1 AND c.`+cases.CaseLive+` ORDER BY c.id, e.id DESC`, repository, kernel.EventAnalysisAttached)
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
		a.Analysis = AnalysisLine(detail)
		asks[id] = a
	}
	return rows.Err()
}

// AnalysisLine is an analysis_attached row's words as the card shows
// them: what the project agent found, and what it recommends.
func AnalysisLine(detail map[string]any) string {
	found, _ := detail["found"].(string)
	line := "The project agent found: " + strings.TrimSpace(found)
	if rec, _ := detail["recommendation"].(string); strings.TrimSpace(rec) != "" {
		line += "\n\nIt recommends: " + strings.TrimSpace(rec)
	}
	return line
}

// caseAsks are the newest question_asked of each live case of repository,
// by case id: every ask names the case it opened or went to.
func (s *digestStore) caseAsks(ctx context.Context, repository string) (map[int64]cases.CaseAsk, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT ON (c.id) c.id, e.at, e.detail
		FROM cases c JOIN events e ON e.task_id = c.task_id AND e.kind = $2
		AND e.detail->>'case_id' = c.id::text
		WHERE c.repository = $1 AND c.`+cases.CaseLive+` ORDER BY c.id, e.id DESC`, repository, kernel.EventQuestionAsked)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	asks := map[int64]cases.CaseAsk{}
	for rows.Next() {
		var id int64
		var a cases.CaseAsk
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
