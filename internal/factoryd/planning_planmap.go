package factoryd

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// CodeMemory is a card's code memory: the exploration step's map of the
// repository and the places of the code the card's work touches, each with
// its excerpt. Every step after the exploration starts from it. Head is the
// commit the exploration read, "" for a memory no exploration filed, such
// as the project agent's reads. At is its last write.
type CodeMemory struct {
	Head string
	At   time.Time
	answers.MapAnswer
}

// CodeMemory is card id's code memory.
func (s *planningStore) CodeMemory(ctx context.Context, id string) (CodeMemory, bool, error) {
	var m CodeMemory
	var raw []byte
	err := s.db.QueryRowContext(ctx, `SELECT head, at, memory FROM code_memories WHERE task_id = $1`, id).Scan(&m.Head, &m.At, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return CodeMemory{}, false, nil
	}
	if err != nil {
		return CodeMemory{}, false, err
	}
	return m, true, json.Unmarshal(raw, &m.MapAnswer)
}

// SetCodeMemory replaces card id's code memory with m.
func (s *planningStore) SetCodeMemory(ctx context.Context, id string, m CodeMemory) error {
	raw, err := json.Marshal(wholeMemory(m.MapAnswer))
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO code_memories (task_id, head, memory) VALUES ($1, $2, $3::jsonb)
		ON CONFLICT (task_id) DO UPDATE SET head = EXCLUDED.head, memory = EXCLUDED.memory, at = now()`, id, m.Head, raw)
	return err
}

// AddPlace adds p to card id's code memory, a memory of p alone when the
// card holds none. It reports false when the memory holds
// answers.MaxPlaces places already.
func (s *planningStore) AddPlace(ctx context.Context, id string, p answers.Place) (bool, error) {
	place, err := json.Marshal([]answers.Place{p})
	if err != nil {
		return false, err
	}
	fresh, err := json.Marshal(wholeMemory(answers.MapAnswer{Memory: []answers.Place{p}}))
	if err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO code_memories (task_id, memory) VALUES ($1, $2::jsonb)
		ON CONFLICT (task_id) DO UPDATE SET memory = jsonb_set(code_memories.memory, '{memory}', code_memories.memory->'memory' || $3::jsonb), at = now()
		WHERE jsonb_array_length(code_memories.memory->'memory') < $4`, id, fresh, place, answers.MaxPlaces)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// wholeMemory is a with an empty list for each list it lacks, so the store
// appends to its places.
func wholeMemory(a answers.MapAnswer) answers.MapAnswer {
	if a.Directories == nil {
		a.Directories = []answers.DirNote{}
	}
	if a.Conventions == nil {
		a.Conventions = []string{}
	}
	if a.Memory == nil {
		a.Memory = []answers.Place{}
	}
	return a
}

// codeMemory is the code memory card t reads, the card that holds it and
// the sites of the spec of t's plan: t's own memory, else its plan's.
// Without either, owner is t, whose first remembered place starts a memory
// of its own.
func (r *planning) codeMemory(ctx context.Context, t kernel.Task) (m CodeMemory, owner string, sites []int, err error) {
	plan, p, _, err := cardPlan(ctx, r.store, t)
	if err != nil {
		return CodeMemory{}, "", nil, err
	}
	sites = p.Spec.sites()
	m, ok, err := r.store.CodeMemory(ctx, t.ID)
	if err != nil || ok || plan.ID == "" {
		return m, t.ID, sites, err
	}
	if m, ok, err = r.store.CodeMemory(ctx, plan.ID); err != nil || !ok {
		return CodeMemory{}, t.ID, sites, err
	}
	return m, plan.ID, sites, nil
}

// planRun is what a plan session shares with the exploration session
// before it: the planner's model, whose provider the exploration keeps,
// the policy version the task pinned, the headroom the activity holds for
// raises and the card's agent time the run's sessions share.
type planRun struct {
	model                  string
	pin                    int64
	room, added, remaining time.Duration
}

// explore runs the exploration step of card t at head unless the card's
// memory was explored at head: a report session on the small alias whose
// brief holds the card's intent and the memory the card held, such as the
// project agent's reads. It files the map and the memory with file_map,
// which replace the memory held, and explore stamps head on them. filed
// is false when the session ended without a filing: the memory held
// stays, and end says how the session ended.
func (r *planning) explore(ctx context.Context, t kernel.Task, repo kernel.Repo, head string, run planRun) (end reportEnd, filed bool, err error) {
	held, ok, err := r.store.CodeMemory(ctx, t.ID)
	if err != nil || (ok && held.Head == head) {
		return reportEnd{}, err == nil, err
	}
	t.SHA = head
	end, err = r.reportSession(ctx, t, repo, run.model, kernel.AuthorStanding(t), stepRepoMap, run.pin, "", nil, nil,
		reportExtra{role: stepRepoMap, alias: policy.Small, directories: []string{"."}, memory: memoryText(held, nil, false), room: run.room, added: run.added, remaining: run.remaining})
	if err != nil {
		return end, false, err
	}
	m, found, err := r.store.CodeMemory(ctx, t.ID)
	if err != nil || !found || (ok && m.At.Equal(held.At)) {
		return end, false, err
	}
	m.Head = head
	return end, true, r.store.SetCodeMemory(ctx, t.ID, m)
}

// planMap runs the exploration step for head, the first step of every
// planner path. A session that ends as a planner step's does without its
// filing, its pod never started, its start failed, the supervisor
// escalated, or the provider or a cap refused it, returns the run's
// result as stop, as that step does; one that filed nothing for another
// reason is an error.
func (r *planning) planMap(ctx context.Context, t kernel.Task, repo kernel.Repo, head string, run planRun) (stop *PlanResult, err error) {
	began := time.Now()
	end, filed, err := r.explore(ctx, t, repo, head, run)
	switch {
	case err != nil || filed:
		return nil, err
	case end.start != nil:
		return &PlanResult{Escalate: r.startEscalated(ctx, t.ID, end.start), StartFailed: true}, nil
	case end.pending != nil:
		return &PlanResult{NotStarted: end.why}, nil
	case end.escalate != "":
		r.record(ctx, t.ID, "plan_escalated", map[string]any{"reason": end.escalate})
		return &PlanResult{Escalate: end.escalate}, nil
	}
	if end.report == "" {
		if refused, err := r.providerRefusal(ctx, t.ID, began, end.why); err != nil || refused.Status != 0 {
			return &PlanResult{Refused: refused}, err
		}
	}
	if end.capped != nil {
		return &PlanResult{Capped: end.capped}, nil
	}
	last := textutil.Truncate(strings.TrimSpace(cmp.Or(end.report, end.why)), 300)
	// no model call of the session was answered: the card's ladder
	// judges it, as it does a session of the coding loop. An activity
	// error would only retry the step until Temporal's attempts ran
	// out, holding the card's place in the work bound.
	answered, err := r.store.ModelAnswered(ctx, t.ID, began)
	if err != nil {
		return nil, err
	}
	if !answered {
		return &PlanResult{NoAnswer: cmp.Or(last, "the session ended with no model answer")}, nil
	}
	return nil, fmt.Errorf("the exploration session of %s ended without filing a code memory: %s", t.ID, last)
}

// memoryText is code memory m as a step's brief shows it, "" for a memory
// with neither map nor places: the map, then the places numbered from 1,
// each with its excerpt. With only, it shows the places sites names and
// no others. Without, sites closes it as the places the spec changes.
func memoryText(m CodeMemory, sites []int, only bool) string {
	if len(m.Directories) == 0 && len(m.Conventions) == 0 && m.Check == "" && len(m.Memory) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Code memory: what the steps before you read of the repository for this card. Each place is a range of a file with its excerpt, read at the commit the card started from.")
	if len(m.Directories) > 0 {
		b.WriteString("\nDirectories:")
		for _, d := range m.Directories {
			fmt.Fprintf(&b, "\n- %s: %s", d.Path, d.Role)
		}
	}
	if len(m.Conventions) > 0 {
		b.WriteString("\nConventions every card follows:")
		for _, c := range m.Conventions {
			b.WriteString("\n- " + c)
		}
	}
	if m.Check != "" {
		b.WriteString("\nCheck: " + m.Check)
	}
	shown := 0
	for i, p := range m.Memory {
		if only && !slices.Contains(sites, i+1) {
			continue
		}
		if shown++; shown == 1 {
			b.WriteString("\nPlaces:")
		}
		fmt.Fprintf(&b, "\n%d. %s:%d-%d", i+1, p.Path, p.From, p.To)
		if p.Why != "" {
			b.WriteString(": " + p.Why)
		}
		for _, l := range strings.Split(strings.TrimRight(p.Excerpt, "\n"), "\n") {
			b.WriteString("\n    " + l)
		}
	}
	switch {
	case only && shown == 0:
		b.WriteString("\nThe spec names no place it changes.")
	case !only && len(sites) > 0:
		names := make([]string, len(sites))
		for i, s := range sites {
			names[i] = fmt.Sprint(s)
		}
		fmt.Fprintf(&b, "\nThe spec changes places %s.", textutil.AndList(names))
	}
	return b.String()
}

// fileMap is the hand-over of file_map: the running card's exploration
// step files its map and its memory, which replace the card's memory.
func (r *planning) fileMap(ctx context.Context, t kernel.Task, raw json.RawMessage) ([]string, error) {
	if t.Status != "running" {
		return []string{policy.ToolFileMap + ": the task is " + t.Status + ", not running"}, nil
	}
	a, found := checkMapFiling(raw)
	if len(found) > 0 {
		return found, nil
	}
	return nil, r.store.SetCodeMemory(ctx, t.ID, CodeMemory{MapAnswer: a})
}

// remember is the hand-over of remember: place p joins the code memory
// the running card t reads, its plan's when the card has none of its own.
func (r *planning) remember(ctx context.Context, t kernel.Task, raw json.RawMessage) ([]string, error) {
	const tool = policy.ToolRemember
	if t.Status != "running" {
		return []string{tool + ": the task is " + t.Status + ", not running"}, nil
	}
	var p answers.Place
	if found := decodeFiling(tool, raw, &p); found != nil {
		return found, nil
	}
	p, found := checkPlace(p)
	if found != "" {
		return []string{tool + ": the place " + found}, nil
	}
	_, owner, _, err := r.codeMemory(ctx, t)
	if err != nil {
		return nil, err
	}
	added, err := r.store.AddPlace(ctx, owner, p)
	if err != nil || added {
		return nil, err
	}
	return []string{fmt.Sprintf("%s: the code memory holds %d places, its most, and takes no more: do not call it again in this card", tool, answers.MaxPlaces)}, nil
}

// checkPlace is place p cleaned, its path and why on one line, its
// excerpt cut at its bound, and what is wrong with it, "" for nothing.
func checkPlace(p answers.Place) (answers.Place, string) {
	p.Path = strings.TrimPrefix(cutLine(p.Path, answers.MaxMapDirPath), "./")
	p.Why = cutLine(p.Why, answers.MaxPlaceWhy)
	p.Excerpt = textutil.Truncate(strings.Trim(p.Excerpt, "\n"), answers.MaxExcerpt)
	switch {
	case p.Path == "" || p.From < 1 || p.To < p.From:
		return p, fmt.Sprintf("%q from %d to %d names no range of a file: name its path, and from at or before to", p.Path, p.From, p.To)
	case strings.TrimSpace(p.Excerpt) == "":
		return p, fmt.Sprintf("%s:%d-%d has no excerpt: copy the lines of the range that matter", p.Path, p.From, p.To)
	}
	return p, ""
}

// cutLine is s on one line, cut at max bytes.
func cutLine(s string, max int) string {
	return textutil.Truncate(textutil.OneLine(s), max)
}

// checkMapFiling is the exploration's filed answer checked and cleaned:
// every text of the map on one line and cut at its bound, blank entries
// dropped, the lists capped. A map with no directory is refused, and a
// memory with no place or a place without a range or an excerpt.
func checkMapFiling(raw json.RawMessage) (answers.MapAnswer, []string) {
	const tool = policy.ToolFileMap
	var in answers.MapAnswer
	if found := decodeFiling(tool, raw, &in); found != nil {
		return answers.MapAnswer{}, found
	}
	out := answers.MapAnswer{Directories: []answers.DirNote{}, Conventions: []string{}, Check: cutLine(in.Check, answers.MaxMapCheck), Memory: []answers.Place{}}
	for _, d := range in.Directories {
		if p := cutLine(d.Path, answers.MaxMapDirPath); p != "" && len(out.Directories) < answers.MaxMapDirs {
			out.Directories = append(out.Directories, answers.DirNote{Path: p, Role: cutLine(d.Role, answers.MaxMapRole)})
		}
	}
	for _, c := range in.Conventions {
		if c = cutLine(c, answers.MaxMapConvention); c != "" && len(out.Conventions) < answers.MaxMapConventions {
			out.Conventions = append(out.Conventions, c)
		}
	}
	var found []string
	if len(out.Directories) == 0 {
		found = append(found, tool+": the map names no directory: file the directories that matter, each with its role")
	}
	if len(in.Memory) == 0 {
		found = append(found, tool+": the memory holds no place: file the places of the code the card's work touches or depends on, each with path, from, to, excerpt and why")
	}
	for i, p := range in.Memory {
		p, wrong := checkPlace(p)
		if wrong != "" {
			found = append(found, fmt.Sprintf("%s: memory place %d, %s", tool, i+1, wrong))
		}
		out.Memory = append(out.Memory, p)
	}
	if len(found) > 0 {
		return answers.MapAnswer{}, found
	}
	return out, nil
}

// siteFindings are the findings on a spec's sites against a code memory of
// places places: each site names one of them, once.
func siteFindings(tool string, sites []int, places int) []string {
	var found []string
	for i, s := range sites {
		switch {
		case s < 1 || s > places:
			found = append(found, fmt.Sprintf("%s: spec site %d names no place of the code memory, which holds places 1 to %d: name a place by its number, or add it with %s first", tool, s, places, policy.ToolRemember))
		case slices.Contains(sites[:i], s):
			found = append(found, fmt.Sprintf("%s: spec site %d stands twice: name it once", tool, s))
		}
	}
	return found
}

// stepMemory is the code memory plan card taskID's planner step reads:
// the criteria step the places the spec changes, every other step the
// whole memory with the spec's sites named.
func (r *planning) stepMemory(ctx context.Context, taskID, step string) (string, error) {
	m, _, err := r.store.CodeMemory(ctx, taskID)
	if err != nil {
		return "", err
	}
	parts, err := r.heldParts(ctx, taskID)
	if err != nil {
		return "", err
	}
	var spec *Spec
	if raw, ok := parts[StepPlanSpec]; ok {
		if p, err := planFragment(raw); err == nil {
			spec = p.Spec
		}
	}
	return memoryText(m, spec.sites(), step == stepPlanCriteria), nil
}

// sites are spec s's sites, none for no spec.
func (s *Spec) sites() []int {
	if s == nil {
		return nil
	}
	return s.Sites
}

// ActivityExplore runs the exploration step of a direct card (Explore).
const ActivityExplore = "Explore"

// Explore runs the exploration step of direct card taskID before its first
// coding session, on model's provider: only for a card filed from an issue
// that holds no code memory. The project agent's card holds the chat's
// reads, which stand in for the step. ran tells whether a session ran, whose agent time the card pays.
func (r *planning) Explore(ctx context.Context, taskID, model string, pin int64, remaining time.Duration) (ran bool, err error) {
	t, repo, err := r.task(ctx, taskID)
	if err != nil || t.Track != policy.TrackDirect || t.Source != kernel.SourceWebhook {
		return false, err
	}
	if _, ok, err := r.store.CodeMemory(ctx, t.ID); err != nil || ok {
		return false, err
	}
	head := t.SHA
	if head == "" {
		if head, err = r.forgejo.BranchHeadSHA(ctx, repo.Owner, repo.Name, kernel.MainBranch); err != nil {
			return false, err
		}
	}
	end, _, err := r.explore(ctx, t, repo, head, planRun{model: model, pin: pin, remaining: remaining})
	return err == nil && end.start == nil && end.pending == nil, err
}
