// Command fake-provider is the load test's model: a server without state
// that answers OpenAI-compatible chat completions from its request alone.
// LiteLLM's model map sends the scripted model here.
package main

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/fakemodel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// sleep is the shell command that keeps a session's sandbox busy for half a minute.
const sleep = "sleep 30"

// retryAfter is how far ahead the 429's Retry-After date lies: an absolute
// moment, the one form the gateway reads as a reset, and near enough for
// LiteLLM to retry at once.
const retryAfter = 2 * time.Second

// nameMax is the plan name's cap the namer tells the model.
const nameMax = 24

// The caps of the card editor's headline and summary (digest's
// editHeadlineMax and editSummaryMax).
const (
	editHeadlineMax = 110
	editSummaryMax  = 600
)

// loadtest is the script line a card's text carries: call, the seconds each
// answer waits, and 429, the session's call that is refused.
var loadtest = regexp.MustCompile(`loadtest: call=(\d+)s(?: 429=(\d+))?`)

// issueTitle is the card's title as the namer's facts state it.
var issueTitle = regexp.MustCompile(`Issue title: ([^\n"\\]+)`)

// stageCut is the line of a planner's draft that names the stage its run
// cuts and its place, at the cards step or at an earlier step of the run.
var stageCut = regexp.MustCompile(`This run(?:'s cards step)? plans stage [a-z0-9-]+, (\d+) of \d+\.`)

func main() {
	listen := flag.String("listen", "127.0.0.1:8080", "listen address")
	dir := flag.String("answers", "testdata", "directory of the canned answers")
	flag.Parse()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/chat/completions", (&server{dir: *dir}).answer)
	log.Printf("fake-provider listens on %s and reads its canned answers from %s", *listen, *dir)
	log.Fatal((&http.Server{Addr: *listen, Handler: mux, ReadHeaderTimeout: 10 * time.Second}).ListenAndServe())
}

// server answers every request from the request and its canned answers.
type server struct{ dir string }

type request struct {
	Stream     bool            `json:"stream"`
	Messages   []message       `json:"messages"`
	Tools      []tool          `json:"tools"`
	ToolChoice json.RawMessage `json:"tool_choice"`
}

type message struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type tool struct {
	Function struct {
		Name       string `json:"name"`
		Parameters struct {
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"parameters"`
	} `json:"function"`
}

// text is the message's content, a string or its text parts.
func (m message) text() string {
	var s string
	if json.Unmarshal(m.Content, &s) == nil {
		return s
	}
	var parts []struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(m.Content, &parts)
	var texts []string
	for _, p := range parts {
		texts = append(texts, p.Text)
	}
	return strings.Join(texts, "\n")
}

// has tells whether req offers the tool name.
func (req *request) has(name string) bool {
	return slices.ContainsFunc(req.Tools, func(t tool) bool { return t.Function.Name == name })
}

// itemWriters are the draft tools that store one item a call, in the
// order a step stores them: the spec, its stages, the criteria, the cards'
// rows, then their briefs.
var itemWriters = []string{"factory-tools_put_spec", "factory-tools_put_stage", "factory-tools_put_criterion", "factory-tools_put_card", "factory-tools_write_brief"}

// writers are the item writers req offers to step: a planner step that
// stores its items one call each. The spec step alone stores the stages.
func (req *request) writers(step string) []string {
	return slices.DeleteFunc(slices.Clone(itemWriters), func(name string) bool {
		return !req.has(name) || name == "factory-tools_put_stage" && step != "spec"
	})
}

// forced is the function tool_choice names and its properties.
func (req *request) forced() (string, map[string]json.RawMessage, bool) {
	var choice struct {
		Type     string `json:"type"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if json.Unmarshal(req.ToolChoice, &choice) != nil || choice.Type != "function" {
		return "", nil, false
	}
	for _, t := range req.Tools {
		if t.Function.Name == choice.Function.Name {
			return t.Function.Name, t.Function.Parameters.Properties, true
		}
	}
	return choice.Function.Name, nil, true
}

// filing is the first filing tool offered, with its step: the tool's name
// after factory-tools_file_.
func (req *request) filing() (name, step string, ok bool) {
	for _, t := range req.Tools {
		if step, ok := strings.CutPrefix(t.Function.Name, "factory-tools_file_"); ok {
			return t.Function.Name, step, true
		}
	}
	return "", "", false
}

func (s *server) answer(w http.ResponseWriter, r *http.Request) {
	var req request
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	turn, text := 0, ""
	for _, m := range req.Messages {
		if m.Role == "assistant" {
			turn++
		}
		text += m.text() + "\n"
	}
	if sc := loadtest.FindStringSubmatch(text); sc != nil {
		secs, _ := strconv.Atoi(sc[1])
		if !pause(r.Context(), time.Duration(secs)*time.Second) {
			return
		}
		if refuse, _ := strconv.Atoi(sc[2]); refuse > 0 && refuse == turn+1 {
			s.refuse(w)
			return
		}
	}
	tool, args, done, err := s.decide(&req, turn, text)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	fakemodel.Answer(w, req.Stream, turn, tool, args, done)
}

// refuse is the scripted 429: a moment ahead, for the gateway to read.
func (s *server) refuse(w http.ResponseWriter) {
	w.Header().Set("Retry-After", time.Now().Add(retryAfter).UTC().Format(http.TimeFormat))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusTooManyRequests)
	fmt.Fprint(w, `{"error":{"message":"load test: this call is refused","type":"rate_limit_error","code":"429"}}`)
}

// decide is the answer to req at its turn: a forced function gets its canned
// arguments; a filing tool's session keeps its sandbox busy, files and ends;
// a session with a shell keeps its sandbox busy and ends; any other ends.
func (s *server) decide(req *request, turn int, text string) (tool string, args any, done string, err error) {
	if forced, props, ok := req.forced(); ok {
		file := forced
		if forced == "answer" {
			file = strings.Join(slices.Sorted(maps.Keys(props)), ",")
			switch file {
			case "name":
				if title := issueTitle.FindStringSubmatch(text); title != nil {
					return forced, map[string]string{"name": cut(title[1], nameMax)}, "", nil
				}
			case cardEditTool:
				return forced, cardEdit(req), "", nil
			case proofJudgmentTool:
				return forced, proofJudgment(req), "", nil
			case fieldRepairTool:
				return forced, fieldRepair(req), "", nil
			}
		}
		args, err := s.canned(file)
		return forced, args, "", err
	}
	if filing, step, ok := req.filing(); ok {
		if args, err := s.canned(proverFile("file_"+step, text)); err == nil {
			// a draft step stores its canned items one call a turn, each
			// writer's in turn, then hands them in
			if writers := req.writers(step); len(writers) > 0 {
				at := turn
				for _, writer := range writers {
					var items []json.RawMessage
					raw, err := s.cannedOf(strings.TrimPrefix(writer, "factory-tools_"), text)
					if err == nil {
						err = json.Unmarshal(raw, &items)
					}
					switch {
					case err != nil:
						return "", nil, "", err
					case at < len(items):
						return writer, items[at], "", nil
					}
					at -= len(items)
				}
				if at == 0 {
					return filing, args, "", nil
				}
				return "", nil, "done", nil
			}
			fileAt := 0
			if req.has("bash") {
				fileAt = 1
				if turn == 0 {
					command, err := s.writes(step, text)
					return "bash", map[string]string{"command": command}, "", err
				}
			}
			if turn == fileAt {
				return filing, args, "", nil
			}
			return "", nil, "done", nil
		}
	}
	if req.has("bash") && turn == 0 {
		return "bash", map[string]string{"command": sleep + "; date >> load.txt"}, "", nil
	}
	return "", nil, "done", nil
}

// keptHoldout is the line of a prover's brief once a human kept the
// canned extra promise (holdouts.json).
const keptHoldout = "- load_file_no_empty_line (extra promise, kind test)"

// proverFile is the canned answer name of a session whose text is a
// prover's brief: name_holdout, which proves the kept extra promise too,
// once the brief holds it.
func proverFile(name, text string) string {
	if strings.Contains(text, keptHoldout) {
		return name + "_holdout"
	}
	return name
}

// writes is the shell command of a filing session's first turn: it keeps
// the sandbox busy, then writes the canned files its step files by path,
// the prover's tests (proof_files.json) under the session's text.
func (s *server) writes(step, text string) (string, error) {
	command := sleep
	if step != "proofs" {
		return command, nil
	}
	raw, err := s.canned(proverFile("proof_files", text))
	if err != nil {
		return "", err
	}
	var files []struct{ Path, Code string }
	if err := json.Unmarshal(raw, &files); err != nil {
		return "", err
	}
	for _, f := range files {
		command += fmt.Sprintf(" && mkdir -p %s && printf %%s %s | base64 -d > %s", filepath.Dir(f.Path), base64.StdEncoding.EncodeToString([]byte(f.Code)), f.Path)
	}
	return command, nil
}

// cardEditTool are the properties of the card editor's answer, which the
// fake writes from the card's own facts rather than from a canned file.
const cardEditTool = "detail,effects,headline,summary"

// proofJudgmentTool is the proof judgment's one property, whose answer the
// fake writes from the input's proofs rather than from a canned file: a
// canned file cannot carry the input's proof ids.
const proofJudgmentTool = "proofs"

// scriptedJudgment is the fake's judgment of every proof. Its canned tests
// fail at main and pass once the plan's cards merge, so can_pass is the
// truth of the scripted proofs, and the reason says who judged.
const scriptedJudgment = "the scripted model judges every proof can_pass"

// proofJudgment is the proof judgment's answer to req, written from the
// input's proofs (factoryd's JudgmentInput, the user message): one
// can_pass entry per proof of the input, in its order, a test that passed
// at main and names no artifact asserting its claim, so the load test's
// plans judge and settle without a real model.
func proofJudgment(req *request) map[string]any {
	type proof struct {
		ID       string `json:"id"`
		Result   string `json:"result"`
		Artifact string `json:"artifact"`
	}
	var at []proof
	for _, m := range req.Messages {
		var in struct {
			Proofs []proof `json:"proofs"`
		}
		if json.Unmarshal([]byte(m.text()), &in) != nil {
			continue
		}
		in.Proofs = slices.DeleteFunc(in.Proofs, func(p proof) bool { return p.ID == "" })
		if len(in.Proofs) > 0 {
			at = in.Proofs
		}
	}
	proofs := []map[string]string{}
	for _, p := range at {
		judged := map[string]string{"proof": p.ID, "judgment": "can_pass", "reason": scriptedJudgment}
		if p.Result == "passed" && p.Artifact == "" {
			judged["asserts"] = "claim"
		}
		proofs = append(proofs, judged)
	}
	return map[string]any{"proofs": proofs}
}

// fieldRepairTool is the field repair's one property, whose answer the fake
// writes from the input's ask rather than from a canned file: a canned file
// cannot carry the input's text or the cap its faults name.
const fieldRepairTool = "text"

// fieldRepairCap is a fault of form's characters line (prompts' checker,
// the only fault a field of form carries) with the cap the text must come
// under.
var fieldRepairCap = regexp.MustCompile(`characters, at most (\d+)`)

// fieldRepair is the field repair's answer to req, written from the input's
// ask (factoryd's FieldRepairAsk, the user message): the field's text cut
// at the smallest cap its faults name, so the check of its field's place
// passes. The ask stays the first user message through the repair's rounds;
// a fault no line names keeps the text, and the repair fails after its
// tries as a model's would.
func fieldRepair(req *request) map[string]any {
	text, limit := "", 0
	for _, m := range req.Messages {
		var ask struct {
			Text   string   `json:"text"`
			Faults []string `json:"faults"`
		}
		if json.Unmarshal([]byte(m.text()), &ask) != nil || ask.Text == "" {
			continue
		}
		text = ask.Text
		for _, f := range ask.Faults {
			if c := fieldRepairCap.FindStringSubmatch(f); c != nil {
				if n, err := strconv.Atoi(c[1]); err == nil && (limit == 0 || n < limit) {
					limit = n
				}
			}
		}
	}
	if limit > 0 {
		text = cut(text, limit)
	}
	return map[string]any{"text": text}
}

// cardEdit is the card editor's answer to req, written from the facts its
// messages carry (digest.CardEditor.EditFacts), so each card's edit names
// that card: the first sentence of the stop's problem as the headline, the
// card's why as the summary, and for each choice the first sentence of the
// effect line code wrote, else one that says the card goes on.
func cardEdit(req *request) map[string]any {
	type effect struct {
		Choice string `json:"choice"`
		Effect string `json:"effect"`
	}
	answer := map[string]any{"headline": "", "summary": "", "effects": []effect{}, "detail": ""}
	for _, m := range req.Messages {
		var facts struct {
			Card struct {
				Why string `json:"why"`
			} `json:"card"`
			Stop struct {
				Problem string `json:"problem"`
			} `json:"stop"`
			Choices []struct {
				Label  string `json:"label"`
				Effect string `json:"effect"`
			} `json:"choices"`
		}
		if json.Unmarshal([]byte(m.text()), &facts) != nil || facts.Stop.Problem == "" {
			continue
		}
		effects := []effect{}
		for _, c := range facts.Choices {
			effects = append(effects, effect{c.Label, cmp.Or(textutil.FirstSentence(textutil.OneLine(c.Effect)), "The card goes on with this choice.")})
		}
		answer["headline"], answer["summary"], answer["effects"] = cut(textutil.FirstSentence(textutil.OneLine(facts.Stop.Problem)), editHeadlineMax), cut(facts.Card.Why, editSummaryMax), effects
	}
	return answer
}

// cannedOf is the canned items of draft tool name for the stage the
// request's draft cuts: <name>_<n> of a stage n past the first, name of
// the first and of a plan of one stage.
func (s *server) cannedOf(name, text string) (json.RawMessage, error) {
	if m := stageCut.FindStringSubmatch(text); m != nil && m[1] != "1" {
		return s.canned(name + "_" + m[1])
	}
	return s.canned(name)
}

// canned is the canned answer name names, its JSON checked.
func (s *server) canned(name string) (json.RawMessage, error) {
	if name == "" || strings.ContainsFunc(name, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == ',')
	}) {
		return nil, fmt.Errorf("no canned answer for %q", name)
	}
	b, err := os.ReadFile(filepath.Join(s.dir, name+".json")) // #nosec G304 -- name holds letters, digits, underscores and commas only
	if err != nil {
		return nil, fmt.Errorf("no canned answer %s.json: %w", name, err)
	}
	if !json.Valid(b) {
		return nil, fmt.Errorf("canned answer %s.json is not JSON", name)
	}
	return json.RawMessage(b), nil
}

// cut is s, at most n runes, cut at its last space before that.
func cut(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)[:n]
	if i := strings.LastIndex(string(r), " "); i > 0 {
		r = r[:i]
	}
	return string(r)
}

// pause waits d, false when the caller hung up meanwhile.
func pause(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
