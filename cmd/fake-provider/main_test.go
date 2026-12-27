package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/digest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// toolCall is one offered tool; tools is the list of them.
func toolCall(name, props string) string {
	return `{"type":"function","function":{"name":"` + name + `","parameters":{"properties":` + props + `}}}`
}

func tools(calls ...string) string { return "[" + strings.Join(calls, ",") + "]" }

func TestAnswerOnTheWire(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc((&server{dir: "testdata"}).answer))
	defer srv.Close()

	_, _, body := ask(t, srv.URL, `{"model":"scripted","messages":[{"role":"system","content":"track"},{"role":"user","content":"{\"state\":{}}"}],"tool_choice":{"type":"function","function":{"name":"answer"}},"tools":`+tools(toolCall("answer", `{"track":{}}`))+`}`)
	if !strings.Contains(body, `"finish_reason":"tool_calls"`) || !strings.Contains(body, `"arguments":"{\"track\":\"direct\"}"`) {
		t.Fatalf("unstreamed: %s", body)
	}

	status, header, body := ask(t, srv.URL, `{"model":"scripted","stream":true,"messages":[{"role":"system","content":"loadtest: call=0s 429=1"},{"role":"user","content":"build it"}],"tools":`+tools(toolCall("bash", `{"command":{}}`))+`}`)
	if status != http.StatusTooManyRequests {
		t.Fatalf("status %d, body %s", status, body)
	}
	if _, err := http.ParseTime(header.Get("Retry-After")); err != nil {
		t.Fatalf("Retry-After %q: %v", header.Get("Retry-After"), err)
	}

	status, header, body = ask(t, srv.URL, `{"model":"scripted","stream":true,"messages":[{"role":"system","content":"loadtest: call=0s"},{"role":"user","content":"build it"}],"tools":`+tools(toolCall("bash", `{"command":{}}`))+`}`)
	lines := strings.Split(strings.TrimSuffix(body, "\n\n"), "\n\n")
	if status != 200 || header.Get("Content-Type") != "text/event-stream" || len(lines) != 3 || lines[2] != "data: [DONE]" {
		t.Fatalf("status %d, content type %q, body %q", status, header.Get("Content-Type"), body)
	}
	chunks := []map[string]any{{}, {}}
	for i := range chunks {
		if !strings.HasPrefix(lines[i], "data: ") {
			t.Fatalf("line %d: %q", i, lines[i])
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(lines[i], "data: ")), &chunks[i]); err != nil {
			t.Fatal(err)
		}
	}
	delta := choice(t, chunks[0])["delta"].(map[string]any)
	call := delta["tool_calls"].([]any)[0].(map[string]any)
	fn := call["function"].(map[string]any)
	var command map[string]string
	if err := json.Unmarshal([]byte(fn["arguments"].(string)), &command); err != nil {
		t.Fatal(err)
	}
	if chunks[0]["object"] != "chat.completion.chunk" || delta["role"] != "assistant" || call["id"] != "call_0" || call["type"] != "function" || fn["name"] != "bash" || command["command"] != "sleep 30; date >> load.txt" {
		t.Fatalf("first chunk %v", chunks[0])
	}
	if choice(t, chunks[1])["finish_reason"] != "tool_calls" || len(choice(t, chunks[1])["delta"].(map[string]any)) != 0 || chunks[1]["usage"].(map[string]any)["total_tokens"] != float64(165) {
		t.Fatalf("last chunk %v", chunks[1])
	}
}

func choice(t *testing.T, chunk map[string]any) map[string]any {
	t.Helper()
	return chunk["choices"].([]any)[0].(map[string]any)
}

func ask(t *testing.T, url, body string) (int, http.Header, string) {
	t.Helper()
	res, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, res.Header, string(b)
}

// editOf is the card editor's answer the fake gives to facts, a user
// message as digest.CardEditor.EditFacts writes it.
func editOf(t *testing.T, url, facts string) digest.CardEditAnswer {
	t.Helper()
	props := `{"headline":{},"summary":{},"detail":{},"effects":{}}`
	body, err := json.Marshal(map[string]any{"model": "scripted", "messages": []map[string]string{{"role": "system", "content": "card-editor"}, {"role": "user", "content": facts}},
		"tool_choice": map[string]any{"type": "function", "function": map[string]string{"name": "answer"}}})
	if err != nil {
		t.Fatal(err)
	}
	req := strings.TrimSuffix(string(body), "}") + `,"tools":` + tools(toolCall("answer", props)) + `}`
	_, _, got := ask(t, url, req)
	var out struct {
		Choices []struct {
			Message struct {
				ToolCalls []struct {
					Function struct{ Arguments string }
				} `json:"tool_calls"`
			}
		}
	}
	if err := json.Unmarshal([]byte(got), &out); err != nil || len(out.Choices) != 1 || len(out.Choices[0].Message.ToolCalls) != 1 {
		t.Fatalf("body %s: %v", got, err)
	}
	var answer digest.CardEditAnswer
	if err := json.Unmarshal([]byte(out.Choices[0].Message.ToolCalls[0].Function.Arguments), &answer); err != nil {
		t.Fatal(err)
	}
	var in any
	if err := json.Unmarshal([]byte(facts), &in); err != nil {
		t.Fatal(err)
	}
	if faults := answer.Faults(in); len(faults) != 0 {
		t.Errorf("the engine refuses the answer: %v", faults)
	}
	return answer
}

// The load test's model edits each card from that card's own facts, never
// from another: of two cards of one project, the plan card's edit names its
// plan and the scan card's its findings, the headline the stop's problem,
// the summary the card's why, and each choice's effect the line code wrote
// for it, else one that says the card goes on.
func TestTheCardEditorsAnswerDescribesTheCardOfTheRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc((&server{dir: "testdata"}).answer))
	defer srv.Close()
	plan := editOf(t, srv.URL, `{"card":{"title":"Add the load file","why":"A human confirms a plan before its cards start."},`+
		`"stop":{"problem":"The load test's plan waits for a human to confirm its three cards"},`+
		`"choices":[{"label":"Confirm the plan","effect":"The three cards start."},{"label":"Ask for changes"}]}`)
	scan := editOf(t, srv.URL, `{"card":{"title":"Decide what loadtest does about 67 known vulnerabilities no update moves","why":"Known vulnerabilities stand in main, and no update of the factory moves them away."},`+
		`"stop":{"problem":"Decide what loadtest does about 67 known vulnerabilities no update moves"},`+
		`"choices":[{"label":"I did it","effect":"Closes the card."},{"label":"Have the factory do it","effect":"Files the work as a card for an agent."},{"label":"Not now"}]}`)
	for _, c := range []struct {
		got  digest.CardEditAnswer
		want digest.CardEditAnswer
	}{
		{plan, digest.CardEditAnswer{Headline: "The load test's plan waits for a human to confirm its three cards", Summary: "A human confirms a plan before its cards start.",
			Effects: []digest.CardEffect{{Choice: "Confirm the plan", Effect: "The three cards start."}, {Choice: "Ask for changes", Effect: "The card goes on with this choice."}}}},
		{scan, digest.CardEditAnswer{Headline: "Decide what loadtest does about 67 known vulnerabilities no update moves",
			Summary: "Known vulnerabilities stand in main, and no update of the factory moves them away.",
			Effects: []digest.CardEffect{{Choice: "I did it", Effect: "Closes the card."}, {Choice: "Have the factory do it", Effect: "Files the work as a card for an agent."},
				{Choice: "Not now", Effect: "The card goes on with this choice."}}}},
	} {
		if !reflect.DeepEqual(c.got, c.want) {
			t.Errorf("edit %+v, want %+v", c.got, c.want)
		}
	}
}

// The proof judgment answers each proof of the input: one entry per proof,
// can_pass, a test that passed at main and names no artifact asserting its
// claim, so the load test's plans judge and settle without a real model.
func TestTheProofJudgmentAnswersEachProofOfTheInput(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc((&server{dir: "testdata"}).answer))
	defer srv.Close()
	const failAtMain = "failed at main: the code on main does not yet do what the test asserts"
	const reason = scriptedJudgment
	in := `{"spec":{"outcome":"load.txt gains its lines"},"proofs":[` +
		`{"id":"load_file_lines","claim":"load.txt holds a line","path":"proofs/load_file_lines/prov_test.go","name":"TestLines","code":"package proofs","result":"failed","result_means":"` + failAtMain + `"},` +
		`{"id":"load-check","claim":"the check runs","path":"proofs/load-check/prov_test.go","name":"TestCheck","code":"package proofs","result":"failed","result_means":"` + failAtMain + `"},` +
		`{"id":"load-shown","claim":"the page shows it","path":"proofs/load-shown/prov_test.go","name":"TestShown","code":"package proofs","artifact":"load-shown.png","result":"passed","result_means":"ran"},` +
		`{"id":"load-kept","claim":"load.txt is kept","path":"proofs/load-kept/prov_test.go","name":"TestKept","code":"package proofs","result":"passed","result_means":"passed"}]}`
	body, err := json.Marshal(map[string]any{"model": "scripted", "messages": []map[string]string{{"role": "system", "content": "proof-judgment"}, {"role": "user", "content": in}},
		"tool_choice": map[string]any{"type": "function", "function": map[string]string{"name": "answer"}}})
	if err != nil {
		t.Fatal(err)
	}
	req := strings.TrimSuffix(string(body), "}") + `,"tools":` + tools(toolCall("answer", `{"proofs":{}}`)) + `}`
	status, _, got := ask(t, srv.URL, req)
	if status != http.StatusOK {
		t.Fatalf("status %d: %s", status, got)
	}
	var res struct {
		Choices []struct {
			Message struct {
				ToolCalls []struct {
					Function struct{ Name, Arguments string }
				} `json:"tool_calls"`
			}
		}
	}
	if err := json.Unmarshal([]byte(got), &res); err != nil || len(res.Choices) != 1 || len(res.Choices[0].Message.ToolCalls) != 1 {
		t.Fatalf("body %s: %v; want one tool call", got, err)
	}
	f := res.Choices[0].Message.ToolCalls[0].Function
	var answer factoryd.ProofJudgmentAnswer
	if f.Name != "answer" || json.Unmarshal([]byte(f.Arguments), &answer) != nil {
		t.Fatalf("tool call %s %s", f.Name, f.Arguments)
	}
	if _, faults, _ := prompts.AnswerTool(reflect.TypeFor[factoryd.ProofJudgmentAnswer]()).Check([]byte(f.Arguments), false); len(faults) > 0 {
		t.Fatalf("the runner refuses the answer: %v", faults)
	}
	var gotProofs struct {
		Proofs []struct {
			Proof, Judgment, Reason, Asserts string
		}
	}
	if err := json.Unmarshal([]byte(f.Arguments), &gotProofs); err != nil {
		t.Fatal(err)
	}
	type judged struct {
		Proof, Judgment, Reason, Asserts string
	}
	want := []judged{{"load_file_lines", "can_pass", reason, ""}, {"load-check", "can_pass", reason, ""}, {"load-shown", "can_pass", reason, ""}, {"load-kept", "can_pass", reason, "claim"}}
	if len(gotProofs.Proofs) != len(want) {
		t.Fatalf("proofs %+v, want %+v", gotProofs.Proofs, want)
	}
	for i := range want {
		g := judged(gotProofs.Proofs[i])
		if g != want[i] {
			t.Errorf("proof %d %+v, want %+v", i, g, want[i])
		}
	}
}

// The field repair answers the input's ask (factoryd's FieldRepairAsk):
// the field's text cut at the smallest cap its faults name, even when the
// ask sits behind a repair round's refusal, so a repair answers instead of
// a 500 and the check of the field's place passes.
func TestTheFieldRepairCutsTheTextAtItsFaultsCap(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc((&server{dir: "testdata"}).answer))
	defer srv.Close()
	long := strings.Repeat("word ", 40)
	askJSON := `{"field":"headline","text":"` + strings.TrimSpace(long) + `","faults":["headline: 200 characters, at most 110"]}`
	refusal := `text: your answer breaks the tool's schema: call text again with each line below fixed and the rest as it was`
	body, err := json.Marshal(map[string]any{"model": "scripted", "messages": []map[string]string{
		{"role": "system", "content": "field-repair"},
		{"role": "user", "content": askJSON},
		{"role": "tool", "content": refusal},
		{"role": "user", "content": refusal},
	}, "tool_choice": map[string]any{"type": "function", "function": map[string]string{"name": "answer"}}})
	if err != nil {
		t.Fatal(err)
	}
	req := strings.TrimSuffix(string(body), "}") + `,"tools":` + tools(toolCall("answer", `{"text":{}}`)) + `}`
	status, _, got := ask(t, srv.URL, req)
	if status != http.StatusOK {
		t.Fatalf("status %d: %s", status, got)
	}
	var res struct {
		Choices []struct {
			Message struct {
				ToolCalls []struct {
					Function struct{ Name, Arguments string }
				} `json:"tool_calls"`
			}
		}
	}
	if err := json.Unmarshal([]byte(got), &res); err != nil || len(res.Choices) != 1 || len(res.Choices[0].Message.ToolCalls) != 1 {
		t.Fatalf("body %s: %v; want one tool call", got, err)
	}
	f := res.Choices[0].Message.ToolCalls[0].Function
	var answer factoryd.FieldRepairAnswer
	if f.Name != "answer" || json.Unmarshal([]byte(f.Arguments), &answer) != nil {
		t.Fatalf("tool call %s %s", f.Name, f.Arguments)
	}
	if _, faults, _ := prompts.AnswerTool(reflect.TypeFor[factoryd.FieldRepairAnswer]()).Check([]byte(f.Arguments), false); len(faults) > 0 {
		t.Fatalf("the runner refuses the answer: %v", faults)
	}
	if n := utf8.RuneCountInString(answer.Text); n == 0 || n > 110 {
		t.Fatalf("repaired text %d runes, want at most 110: %q", n, answer.Text)
	}
	if !strings.HasPrefix(strings.TrimSpace(long), answer.Text) {
		t.Fatalf("repaired text %q is not the ask's text cut", answer.Text)
	}
}

func TestCanned(t *testing.T) {
	answered[answers.TrackAnswer](t)
	answered[factoryd.ScreenedAnswer](t)
	answered[factoryd.ThinAnswer](t)
	holds[answers.ScreeningAnswer](t, "file_screening")
	answered[factoryd.NameAnswer](t)
	answered[factoryd.JudgementAnswer](t)
	answered[factoryd.ReviewAnswer](t)
	holds[answers.SpecAnswer](t, "file_spec")
	holds[answers.CriteriaAnswer](t, "file_criteria")
	holds[answers.CardsAnswer](t, "file_cards")
	holds[[]answers.SpecPut](t, "put_spec")
	holds[[]answers.StagePut](t, "put_stage")
	holds[[]answers.Criterion](t, "put_criterion")
	holds[[]answers.Card](t, "put_card")
	holds[[]answers.BriefWrite](t, "write_brief")
	holds[[]answers.Criterion](t, "put_criterion_2")
	holds[[]answers.Card](t, "put_card_2")
	holds[[]answers.BriefWrite](t, "write_brief_2")
	holds[gateway.ProofsIn](t, "file_proofs")
	holds[gateway.ProofsIn](t, "file_proofs_holdout")
	holds[factoryd.HoldoutAnswer](t, "holdouts")
}

// answered is holds for a struct the answer tool carries: the file's name is
// the sorted property names of T's schema, as the provider picks it.
func answered[T any](t *testing.T) {
	t.Helper()
	props := prompts.AnswerTool(reflect.TypeFor[T]()).Parameters["properties"].(map[string]any)
	holds[T](t, strings.Join(slices.Sorted(maps.Keys(props)), ","))
}

// holds decodes the canned answer name.json into T, refusing a field the
// type lacks, and checks a struct against T's schema.
func holds[T any](t *testing.T, name string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var v T
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if reflect.TypeFor[T]().Kind() != reflect.Struct {
		return
	}
	if _, faults, _ := prompts.AnswerTool(reflect.TypeFor[T]()).Check(b, false); len(faults) > 0 {
		t.Fatalf("%s: %v", name, faults)
	}
}

// A spec, a criteria and a cards session each store their canned items
// one call a turn, the spec its stages after its fields, a cards session
// its rows and then their briefs, then hand them in with the step's tool
// and end. The turn of the plan's second stage, which its draft names,
// adds no criterion and cuts the second stage's two cards.
func TestEachDraftSessionPutsItsItemsThenHandsIn(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc((&server{dir: "testdata"}).answer))
	defer srv.Close()
	const (
		second         = "The plan draft, a copy of revision 1. This run plans stage load-more, 2 of 2."
		secondCriteria = "The plan draft, a copy of revision 1. This run's cards step plans stage load-more, 2 of 2."
	)
	for _, c := range []struct {
		filing, text string
		puts         []string
		turns        [][]string
	}{
		{"file_spec", "plan it", []string{"put_spec", "put_stage"}, [][]string{
			{`"name":"factory-tools_put_spec"`, `"arguments":"{\"outcome\":\"The repository gains a text file`},
			{`"name":"factory-tools_put_stage"`, `"arguments":"{\"id\":\"load-file\",`},
			{`"name":"factory-tools_put_stage"`, `"arguments":"{\"id\":\"load-more\",`},
			{`"name":"factory-tools_file_spec"`, `"arguments":"{\"questions\":[]}"`},
		}},
		{"file_criteria", secondCriteria, []string{"put_criterion", "put_stage"}, [][]string{
			{`"name":"factory-tools_file_criteria"`, `"arguments":"{}"`},
		}},
		{"file_cards", second, []string{"put_card", "write_brief", "edit_brief"}, [][]string{
			{`"name":"factory-tools_put_card"`, `"arguments":"{\"key\":\"load-third-line\",`},
			{`"name":"factory-tools_put_card"`, `"arguments":"{\"key\":\"load-check-more\",`},
			{`"name":"factory-tools_write_brief"`, `"arguments":"{\"key\":\"load-third-line\",`},
			{`"name":"factory-tools_write_brief"`, `"arguments":"{\"key\":\"load-check-more\",`},
			{`"name":"factory-tools_file_cards"`, `"arguments":"{}"`},
		}},
		{"file_criteria", "plan it", []string{"put_criterion", "put_stage"}, [][]string{
			{`"name":"factory-tools_put_criterion"`, `\"id\":\"load_file_lines\"`},
			{`"name":"factory-tools_file_criteria"`, `"arguments":"{}"`},
		}},
		{"file_cards", "plan it", []string{"put_card", "write_brief", "edit_brief"}, [][]string{
			{`"name":"factory-tools_put_card"`, `"arguments":"{\"key\":\"load-file\",`},
			{`"name":"factory-tools_put_card"`, `"arguments":"{\"key\":\"load-second-line\",`},
			{`"name":"factory-tools_put_card"`, `"arguments":"{\"key\":\"load-check\",`},
			{`"name":"factory-tools_write_brief"`, `"arguments":"{\"key\":\"load-file\",\"text\":\"## What to build`},
			{`"name":"factory-tools_write_brief"`, `"arguments":"{\"key\":\"load-second-line\",`},
			{`"name":"factory-tools_write_brief"`, `"arguments":"{\"key\":\"load-check\",`},
			{`"name":"factory-tools_file_cards"`, `"arguments":"{}"`},
		}},
	} {
		calls := []string{toolCall("factory-tools_"+c.filing, `{}`)}
		for _, put := range c.puts {
			calls = append(calls, toolCall("factory-tools_"+put, `{"key":{}}`))
		}
		offered := tools(calls...)
		for turn, want := range append(c.turns, []string{`"finish_reason":"stop"`}) {
			messages := `{"role":"user","content":"` + c.text + `"}` + strings.Repeat(`,{"role":"assistant","content":"ok"}`, turn)
			_, _, body := ask(t, srv.URL, `{"model":"scripted","messages":[`+messages+`],"tools":`+offered+`}`)
			for _, w := range want {
				if !strings.Contains(body, w) {
					t.Fatalf("%s turn %d: %s, want %s", c.filing, turn, body, w)
				}
			}
		}
	}
}

// A prover session writes its canned tests into the workspace on its
// first turn, then names each by its path in file_proofs, with no code:
// the sandbox's proxy sends each file. A brief that holds the kept extra
// promise of holdouts.json gets its test too.
func TestTheProverWritesItsTestsThenFilesTheirPaths(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc((&server{dir: "testdata"}).answer))
	defer srv.Close()
	offered := tools(toolCall("bash", `{"command":{}}`), toolCall("factory-tools_file_proofs", `{"proofs":{}}`))
	for _, c := range []struct{ brief, files string }{
		{"prove it", "proof_files"},
		{"prove it\\n" + keptHoldout + ": The load file holds no empty line.", "proof_files_holdout"},
	} {
		raw, err := os.ReadFile(filepath.Join("testdata", c.files+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var files []struct{ Path, Code string }
		if err := json.Unmarshal(raw, &files); err != nil || len(files) == 0 {
			t.Fatalf("%s.json: %v, %d files", c.files, err, len(files))
		}
		call := func(turn int) (string, string) {
			t.Helper()
			messages := `{"role":"user","content":"` + c.brief + `"}` + strings.Repeat(`,{"role":"assistant","content":"ok"}`, turn)
			_, _, body := ask(t, srv.URL, `{"model":"scripted","messages":[`+messages+`],"tools":`+offered+`}`)
			var res struct {
				Choices []struct {
					Message struct {
						ToolCalls []struct {
							Function struct{ Name, Arguments string }
						} `json:"tool_calls"`
					}
				}
			}
			if err := json.Unmarshal([]byte(body), &res); err != nil || len(res.Choices) != 1 || len(res.Choices[0].Message.ToolCalls) != 1 {
				t.Fatalf("%s turn %d: %s, %v; want one tool call", c.files, turn, body, err)
			}
			f := res.Choices[0].Message.ToolCalls[0].Function
			return f.Name, f.Arguments
		}
		name, args := call(0)
		var bash struct{ Command string }
		want := "sleep 30"
		for _, f := range files {
			want += " && mkdir -p " + filepath.Dir(f.Path) + " && printf %s " + base64.StdEncoding.EncodeToString([]byte(f.Code)) + " | base64 -d > " + f.Path
		}
		if err := json.Unmarshal([]byte(args), &bash); err != nil || name != "bash" || bash.Command != want {
			t.Fatalf("%s turn 0: %s %s, %v; want bash %q", c.files, name, args, err, want)
		}
		name, args = call(1)
		var filed struct{ Proofs []map[string]string }
		if err := json.Unmarshal([]byte(args), &filed); err != nil || name != "factory-tools_file_proofs" || len(filed.Proofs) != len(files) {
			t.Fatalf("%s turn 1: %s %s, %v; want file_proofs naming %d paths", c.files, name, args, err, len(files))
		}
		for i, f := range files {
			if filed.Proofs[i]["path"] != f.Path || filed.Proofs[i]["code"] != "" {
				t.Fatalf("%s turn 1: proof %d %v, want the path %s and no code", c.files, i, filed.Proofs[i], f.Path)
			}
		}
	}
}

// The prover's brief that factoryd writes for the kept extra promise of
// holdouts.json is the brief the scripted prover proves it on.
func TestTheProversBriefOfTheKeptPromiseTakesItsTest(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "holdouts.json"))
	if err != nil {
		t.Fatal(err)
	}
	var canned struct{ Holdouts []gateresults.PlanProof }
	if err := json.Unmarshal(raw, &canned); err != nil || len(canned.Holdouts) != 1 {
		t.Fatalf("holdouts.json: %v, %+v", err, canned)
	}
	for i := range canned.Holdouts {
		canned.Holdouts[i].Idx, canned.Holdouts[i].Origin, canned.Holdouts[i].State = i+1, gateresults.ProofOriginHoldout, gateresults.ProofOkayed
	}
	brief := factoryd.ProverGuide(plans.Plan{}, canned.Holdouts, nil)
	if got := proverFile("proof_files", brief); got != "proof_files_holdout" {
		t.Fatalf("proverFile on the brief\n%s\n= %s, want proof_files_holdout", brief, got)
	}
}

// A stop whose problem holds two sentences and a choice whose effect line
// code wrote holds two get an edit of one sentence each, which the engine's
// own check accepts (editOf runs it): the first of each.
func TestTheCardEditorsAnswerKeepsOneSentenceOfAStopAndOfAnEffect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc((&server{dir: "testdata"}).answer))
	defer srv.Close()
	got := editOf(t, srv.URL, `{"card":{"title":"Plan #88","why":"The card used its sessions."},`+
		`"stop":{"problem":"The card used all 3 sessions. How should it go on?"},`+
		`"choices":[{"label":"End the card","effect":"Ends the card. Its branch stays."},{"label":"Go on"}]}`)
	want := digest.CardEditAnswer{Headline: "The card used all 3 sessions.", Summary: "The card used its sessions.",
		Effects: []digest.CardEffect{{Choice: "End the card", Effect: "Ends the card."}, {Choice: "Go on", Effect: "The card goes on with this choice."}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("edit %+v, want %+v", got, want)
	}
}
