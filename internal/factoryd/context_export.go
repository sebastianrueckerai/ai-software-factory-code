package factoryd

// ExportContext reads one card's context fixture from the live store: the
// texts kept, scrubbed of tokens and masked of emails, a leftover email
// refusing the export with its JSON path. AGENTS.md and the repository
// map come from the repository's local clone at the card's SHA, since the
// exporter holds no Forgejo credential.

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// contextThreadRows is how many of the thread's newest rows the export
// keeps, the window a turn replays.
const contextThreadRows = 40

// ExportContext is the context fixture of the card of repository's issue;
// ErrNotFound when no card has the issue.
func (e *FixtureExporter) ExportContext(ctx context.Context, repository string, issue int64) (ContextFixture, error) {
	t, ok, err := e.Store.TaskByIssue(ctx, repository, issue)
	if err != nil {
		return ContextFixture{}, err
	}
	if !ok {
		return ContextFixture{}, fmt.Errorf("%s#%d: no card has this issue: %w", repository, issue, ErrNotFound)
	}
	f := ContextFixture{Card: e.contextCard(t), Facts: e.contextFacts(t)}
	if f.Brief, err = ReadCardBrief(ctx, e.Store, t.ID); err != nil {
		return ContextFixture{}, err
	}
	if f.PosterInfo, err = e.contextPosterInfo(ctx, t); err != nil {
		return ContextFixture{}, err
	}
	if f.Findings, err = e.contextFindings(ctx, t); err != nil {
		return ContextFixture{}, err
	}
	tl, err := e.Objects.Get(ctx, "sessions/"+t.ID+"/timeline.jsonl")
	if err != nil {
		return ContextFixture{}, fmt.Errorf("read the timeline: %w", err)
	}
	if f.CheckIn, err = e.contextCheckIn(ctx, t, tl); err != nil {
		return ContextFixture{}, err
	}
	if f.Thread, err = e.contextThread(ctx, t); err != nil {
		return ContextFixture{}, err
	}
	if e.Clone != "" {
		if f.AgentsMD, err = gitShowFile(e.Clone, t.SHA, "AGENTS.md"); err != nil {
			return ContextFixture{}, err
		}
		if f.Map, err = e.contextMap(ctx, t); err != nil {
			return ContextFixture{}, err
		}
	}
	if err := e.scrubContext(&f); err != nil {
		return ContextFixture{}, err
	}
	return f, nil
}

// contextCard is the card's own row.
func (e *FixtureExporter) contextCard(t Task) ContextCard {
	return ContextCard{ID: t.ID, Issue: t.IssueNumber, IssueURL: e.issueURL(t), Repository: t.Repository, SHA: t.SHA, Status: t.Status, Source: t.Source,
		Author: t.Author, AuthorWriter: t.AuthorWriter, Standing: t.Standing(), BudgetEUR: t.BudgetEUR, SpentEUR: t.EnforcedSpent(),
		Attempt: t.Usage.Attempts + t.Usage.ExtraAttempts, Size: t.Size, RequiredCapabilities: t.RequiredCapabilities}
}

// contextFacts are the session's numbers as the brief states them: the
// card's money, the class's agent time less what the card spent of it,
// and the session the next one is.
func (e *FixtureExporter) contextFacts(t Task) SessionFacts {
	_, proj, _ := e.Policy.ProjectOf(t.Repository)
	agentTime, _ := e.Policy.Document.TimeOf(policyClassOf(t), e.Policy.Processes[proj.Process], proj)
	return SessionFacts{BudgetEUR: t.BudgetEUR, SpentEUR: t.EnforcedSpent(), ReserveEUR: e.Policy.Document.Limits.GateReserve(),
		TimeLeft: max(agentTime-t.Usage.AgentTime-t.Usage.ExtraTime, 0),
		Attempt:  t.Usage.Attempts + t.Usage.ExtraAttempts + 1, Sessions: e.Policy.Document.Limits.Sessions,
		Size: t.Size, LargeLines: e.Policy.Document.Risk.LargeLines, Usage: t.Usage}
}

// policyClassOf is the task's first required capability, the coder class
// when it names none.
func policyClassOf(t Task) string {
	if len(t.RequiredCapabilities) > 0 {
		return t.RequiredCapabilities[0]
	}
	return "coder"
}

// cardDirectoriesOf is the directories line a plan's card issue carries,
// the planner's own label.
func cardDirectoriesOf(body string) []string {
	for l := range strings.Lines(body) {
		key, v, _ := strings.Cut(l, ":")
		if !strings.EqualFold(strings.TrimSpace(key), cardDirectories) {
			continue
		}
		var dirs []string
		for d := range strings.SplitSeq(v, ",") {
			if d = strings.TrimSpace(d); d != "" {
				dirs = append(dirs, d)
			}
		}
		return dirs
	}
	return nil
}

// issueURL is the card's issue's public link, the one its brief carries.
func (e *FixtureExporter) issueURL(t Task) string {
	if t.IssueNumber == 0 {
		return ""
	}
	return fmt.Sprintf("%s/%s/issues/%d", cmp.Or(e.ForgejoURL, "https://git.example"), t.Repository, t.IssueNumber)
}

// contextPosterInfo is what the issue's author answered the agent's
// information requests, as the run state reads it.
func (e *FixtureExporter) contextPosterInfo(ctx context.Context, t Task) ([]string, error) {
	events, err := e.Store.IntakeEvents(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	asks, err := e.Store.AskAnchors(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	tl, err := e.Objects.Get(ctx, "sessions/"+t.ID+"/timeline.jsonl")
	if err != nil {
		return nil, fmt.Errorf("read the timeline: %w", err)
	}
	_, _, info, _, _ := posterInfoFrom(events, asks, stageStarts(tl))
	return info, nil
}

// contextFindings are the change requests the card has not addressed, as
// the brief's findings name them.
func (e *FixtureExporter) contextFindings(ctx context.Context, t Task) ([]string, error) {
	pending, err := e.Store.UnaddressedChangeRequests(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range pending {
		out = append(out, changeRequested(p.Author, p.Body, p.CreatedAt))
	}
	return out, nil
}

// contextCheckIn is the card's last check-in as the timeline keeps it,
// with the session tail it judged, cut as the check-in cuts it. The
// guidance rides the step beside the record, which keeps it too.
func (e *FixtureExporter) contextCheckIn(ctx context.Context, t Task, tl []byte) (*ContextCheckIn, error) {
	var last *ContextCheckIn
	for line := range bytes.Lines(tl) {
		var l struct {
			Step     string         `json:"step"`
			Record   *CheckInRecord `json:"record"`
			Guidance string         `json:"guidance"`
		}
		if json.Unmarshal(line, &l) != nil || (l.Step != "checkin" && l.Step != "supervisor") {
			continue
		}
		c := &ContextCheckIn{Detector: timelineString(line, "detector"), Trip: timelineString(line, "trip"), Guidance: l.Guidance}
		if l.Record != nil {
			c.Moment, c.Session, c.ParentSession = l.Record.Moment, l.Record.Session, l.Record.ParentSession
			c.Decision, c.ReasonKind, c.Reason = l.Record.Decision, l.Record.ReasonKind, l.Record.Reason
			c.Guidance = cmp.Or(l.Record.Guidance, l.Guidance)
		}
		last = c
	}
	if last == nil {
		return nil, nil
	}
	session := cmp.Or(last.ParentSession, last.Session)
	if session == "" {
		return last, nil
	}
	rec, err := e.Objects.Get(ctx, "sessions/"+t.ID+"/"+session+".jsonl")
	if err != nil {
		return nil, fmt.Errorf("read session %s's record: %w", session, err)
	}
	last.Tail = string(cutTail(rec, e.Policy.Document.Limits.CheckinTailBytes()))
	return last, nil
}

// timelineString is one top-level JSON string field of a timeline line,
// "" for none.
func timelineString(line []byte, name string) string {
	var m map[string]any
	if json.Unmarshal(line, &m) != nil {
		return ""
	}
	s, _ := m[name].(string)
	return s
}

// ContextChat is the chat store the context export reads a card's thread
// through: PGStore, or a fixture in a test.
type ContextChat interface {
	CardThreadFor(ctx context.Context, repository, taskID string) (string, int64, bool, error)
	ProjectConversations(ctx context.Context, repository string) ([]ChatConversation, error)
	ChatMessages(ctx context.Context, repository, login string, conversation int64, limit int) ([]ChatMessage, error)
	Conversation(ctx context.Context, repository, login string, conversation int64) (ChatConversation, bool, error)
}

// contextThread is the card's console thread with its rows. The store
// binds a thread to the card; when it holds none, the export falls back
// to the repository's thread that holds the most rows, and Bound says so.
func (e *FixtureExporter) contextThread(ctx context.Context, t Task) (*ContextThread, error) {
	login, conv, bound, err := e.Chat.CardThreadFor(ctx, t.Repository, t.ID)
	if err != nil {
		return nil, err
	}
	if !bound {
		threads, err := e.Chat.ProjectConversations(ctx, t.Repository)
		if err != nil {
			return nil, err
		}
		// a real thread, not the inbox that swallows every card's rows
		threads = slices.DeleteFunc(threads, func(c ChatConversation) bool { return c.Inbox })
		if len(threads) == 0 {
			return nil, nil
		}
		best := slices.MaxFunc(threads, func(a, b ChatConversation) int { return int(a.Messages - b.Messages) })
		if best.Messages == 0 {
			return nil, nil
		}
		login, conv = best.Login, best.Number
	}
	rows, err := e.Chat.ChatMessages(ctx, t.Repository, login, conv, contextThreadRows)
	if err != nil {
		return nil, err
	}
	th := &ContextThread{Login: login, Conversation: conv, Bound: bound, Rows: rows}
	if c, ok, err := e.Chat.Conversation(ctx, t.Repository, login, conv); err == nil && ok {
		th.Title, th.Summary = c.Title, c.Summary
	}
	return th, nil
}

// scrubContext scrubs every string of the fixture of tokens, masks the
// emails whose login or mail domain the exporter knows, and refuses a
// leftover email with its JSON path.
func (e *FixtureExporter) scrubContext(f *ContextFixture) error {
	terms := append(slices.Clone(e.Mask), "factory-agent", "factory-wip", "noreply", f.Card.Author)
	if f.Thread != nil {
		terms = append(terms, f.Thread.Login)
	}
	terms = slices.DeleteFunc(terms, func(t string) bool { return t == "" })
	return e.scrubValue(reflect.ValueOf(f).Elem(), "$", terms)
}

// scrubValue walks v of the fixture tree, scrubbing every string it holds.
// A map's values are scrubbed into a rebuilt map: a value read out of a map
// cannot be written in place.
func (e *FixtureExporter) scrubValue(v reflect.Value, path string, terms []string) error {
	switch v.Kind() {
	case reflect.String:
		out, err := e.contextText(v.String(), path, terms)
		if err != nil {
			return err
		}
		v.SetString(out)
	case reflect.Struct:
		for i := range v.NumField() {
			field := v.Type().Field(i)
			if field.PkgPath != "" || field.Tag.Get("json") == "-" {
				continue // unexported fields never marshal, so never leave
			}
			name := strings.Split(cmp.Or(field.Tag.Get("json"), field.Name), ",")[0]
			if err := e.scrubValue(v.Field(i), path+"."+name, terms); err != nil {
				return err
			}
		}
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			if err := e.scrubValue(v.Index(i), fmt.Sprintf("%s[%d]", path, i), terms); err != nil {
				return err
			}
		}
	case reflect.Map:
		if v.IsNil() {
			return nil
		}
		scrubbed := reflect.MakeMapWithSize(v.Type(), v.Len())
		for _, k := range v.MapKeys() {
			nv := reflect.New(v.Type().Elem()).Elem()
			nv.Set(v.MapIndex(k))
			if err := e.scrubValue(nv, fmt.Sprintf("%s[%v]", path, k), terms); err != nil {
				return err
			}
			scrubbed.SetMapIndex(k, nv)
		}
		v.Set(scrubbed)
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			return e.scrubValue(v.Elem(), path, terms)
		}
	}
	return nil
}

// contextText is one string of the fixture: scrubbed of tokens, its known
// emails masked to the stand-in, and an email that stays refuses the
// export, naming where it sits.
func (e *FixtureExporter) contextText(s, path string, terms []string) (string, error) {
	s = e.Scrub.String(norm.NFKC.String(s))
	s = emailShape.ReplaceAllStringFunc(s, func(m string) string {
		local, domain, _ := strings.Cut(m, "@")
		for _, term := range terms {
			if strings.EqualFold(local, term) || strings.EqualFold(domain, term) {
				return standInEmail
			}
		}
		return m
	})
	for _, m := range emailShape.FindAllString(s, -1) {
		if m != standInEmail {
			return "", fmt.Errorf("%s holds the email address %s: to mask it, add its login or its mail domain to the export's FIXTURE_MASK (comma-separated)", path, m)
		}
	}
	return s, nil
}

// gitShowFile is one file of the clone's commit, "" when the commit holds
// none: the exporter reads the repository through git, holding no Forgejo
// credential.
func gitShowFile(clone, sha, name string) (string, error) {
	if sha == "" {
		return "", nil
	}
	out, err := exec.Command("git", "-C", clone, "show", sha+":"+name).Output() // #nosec G204 -- the clone is the caller's own path, named by configuration; the sha is the card's row's
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return "", nil
		}
		return "", fmt.Errorf("git show %s:%s: %w", sha, name, err)
	}
	return string(out), nil
}

// contextMap is the card's repository map: RepoMap over the clone's tree
// at the card's SHA, the directories the card names.
func (e *FixtureExporter) contextMap(ctx context.Context, t Task) (string, error) {
	if t.SHA == "" {
		return "", nil
	}
	_, body, _ := strings.Cut(t.Objective, "\n\n")
	dirs := askedDirectories(body)
	if len(dirs) == 0 {
		dirs = cardDirectoriesOf(body)
	}
	if pc, _, ok, err := planCardOf(ctx, e.Store, t); err != nil {
		return "", err
	} else if ok {
		dirs = pc.Directories
	}
	if len(dirs) == 0 {
		return "", nil
	}
	args := append([]string{"-C", e.Clone, "archive", "--format=tar", t.SHA}, dirs...)
	out, err := exec.CommandContext(ctx, "git", args...).Output() // #nosec G204 -- the clone is configuration; the sha and the directories are the card's row's
	if err != nil {
		return "", fmt.Errorf("git archive %s: %w", t.SHA, err)
	}
	dir, err := os.MkdirTemp("", "context-map-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir) // #nosec G104 -- best-effort scratch cleanup
	if err := extractTar(out, dir); err != nil {
		return "", err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	return RepoMap(root.FS(), dirs), nil
}

// extractTar reads a tar ball into dir.
func extractTar(b []byte, dir string) error {
	r := tar.NewReader(bytes.NewReader(b))
	for {
		h, err := r.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		name := filepath.Join(dir, filepath.Clean("/"+h.Name)) // #nosec G305 -- the ball is git's own; the path is rooted at the scratch dir
		if err := os.MkdirAll(filepath.Dir(name), 0o750); err != nil {
			return err
		}
		body, err := io.ReadAll(r)
		if err != nil {
			return err
		}
		if err := os.WriteFile(name, body, 0o600); err != nil {
			return err
		}
	}
}
