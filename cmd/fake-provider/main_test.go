package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
)

// toolCall is one offered tool; tools is the list of them.
func toolCall(name, props string) string {
	return `{"type":"function","function":{"name":"` + name + `","parameters":{"properties":` + props + `}}}`
}

// wire is the canned answer name.json as the wire carries a tool call's
// arguments.
func wire(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return arguments(t, json.RawMessage(b))
}

func tools(calls ...string) string { return "[" + strings.Join(calls, ",") + "]" }

// arguments is args as the wire carries them, "" for none.
func arguments(t *testing.T, args any) string {
	t.Helper()
	if args == nil {
		return ""
	}
	b, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestDecide(t *testing.T) {
	srv := &server{dir: "testdata"}
	const user = `{"role":"user","content":"Load test card\nloadtest: call=30s 429=2\nIssue title: Load test plan 3\nMake it so."}`
	const forced = `{"type":"function","function":{"name":"answer"}}`
	for _, tc := range []struct {
		name, tools, choice string
		turn                int
		tool, args, done    string
		fails               bool
	}{
		{"a forced answer gets the file its properties name", tools(toolCall("answer", `{"track":{}}`)), forced, 0, "answer", `{"track":"direct"}`, "", false},
		{"a forced name is the card's title", tools(toolCall("answer", `{"name":{}}`)), forced, 0, "answer", `{"name":"Load test plan 3"}`, "", false},
		{"a forced answer without a file fails", tools(toolCall("answer", `{"findings":{}}`)), forced, 0, "", "", "", true},
		{"a map session files at its first turn, it has no shell", tools(toolCall("factory-tools_file_map", `{"directories":{}}`)), `"auto"`, 0, "factory-tools_file_map", `{"directories":[{"path":"cmd/server","role":"the main package: the server's entry point and its flags"},{"path":"internal/server","role":"the HTTP server, its handlers and their tests"},{"path":"web","role":"the browser app, its scripts and its tests"},{"path":"deploy","role":"the Kubernetes manifests of the service"},{"path":"docs","role":"the spec"}],"conventions":["Go code lives under cmd and internal, a test beside the code it tests."],"check":"go test ./...","memory":[{"path":"cmd/server/main.go","from":1,"to":3,"excerpt":"package main\n\nfunc main() {","why":"the server's entry point, which every change starts from"}]}`, "", false},
		{"the map session's second turn ends", tools(toolCall("factory-tools_file_map", `{"directories":{}}`)), `"auto"`, 1, "", "", "done", false},
		{"a spec session sleeps first", tools(toolCall("bash", `{"command":{}}`), toolCall("factory-tools_file_spec", `{"spec":{}}`)), `"auto"`, 0, "bash", `{"command":"sleep 30"}`, "", false},
		{"a spec session files at its second turn", tools(toolCall("bash", `{"command":{}}`), toolCall("factory-tools_file_spec", `{"spec":{}}`)), `"auto"`, 1, "factory-tools_file_spec", `{"spec":{"outcome":"The repository gains a text file named load.txt at its root. Every session of the load test appends one timestamp line to it, in the output format of the date command. No code changes.","glossary":["load file: the file load.txt at the root of the repository, one timestamp line per session"],"deploy":false},"summary":"Three cards, one after the other: the first adds the load file with one timestamp line, the second appends a second line, and the third judges the file on the merged result with the plan's one criterion.","questions":[]}`, "", false},
		{"the spec session's third turn ends", tools(toolCall("bash", `{"command":{}}`), toolCall("factory-tools_file_spec", `{"spec":{}}`)), `"auto"`, 2, "", "", "done", false},
		{"a prover session sleeps first", tools(toolCall("bash", `{"command":{}}`), toolCall("factory-tools_file_proofs", `{"proofs":{}}`)), `"auto"`, 0, "bash", `{"command":"sleep 30"}`, "", false},
		{"a prover session files at its second turn", tools(toolCall("bash", `{"command":{}}`), toolCall("factory-tools_file_proofs", `{"proofs":{}}`)), `"auto"`, 1, "factory-tools_file_proofs", wire(t, "file_proofs"), "", false},
		{"the prover session's third turn ends", tools(toolCall("bash", `{"command":{}}`), toolCall("factory-tools_file_proofs", `{"proofs":{}}`)), `"auto"`, 2, "", "", "done", false},
		{"a coding session's first turn keeps its sandbox busy", tools(toolCall("bash", `{"command":{}}`), toolCall("write", `{"filePath":{}}`)), `"auto"`, 0, "bash", `{"command":"sleep 30; date \u003e\u003e load.txt"}`, "", false},
		{"the coding session's second turn ends", tools(toolCall("bash", `{"command":{}}`), toolCall("write", `{"filePath":{}}`)), `"auto"`, 1, "", "", "done", false},
		{"a title request ends", `[]`, ``, 0, "", "", "done", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var msgs []string
			for range tc.turn {
				msgs = append(msgs, `{"role":"assistant","content":null}`)
			}
			choice := ""
			if tc.choice != "" {
				choice = `,"tool_choice":` + tc.choice
			}
			var req request
			if err := json.Unmarshal([]byte(`{"messages":[`+strings.Join(append(msgs, user), ",")+`],"tools":`+tc.tools+choice+`}`), &req); err != nil {
				t.Fatal(err)
			}
			tool, args, done, err := srv.decide(&req, tc.turn, user)
			if tc.fails {
				if err == nil {
					t.Fatalf("got %s %s, want an error", tool, arguments(t, args))
				}
				return
			}
			if err != nil || tool != tc.tool || done != tc.done || arguments(t, args) != tc.args {
				t.Fatalf("got %q %s %q %v, want %q %s %q", tool, arguments(t, args), done, err, tc.tool, tc.args, tc.done)
			}
		})
	}
}

func TestAnswerOnTheWire(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc((&server{dir: "testdata"}).answer))
	defer srv.Close()

	_, _, body := ask(t, srv.URL, `{"model":"scripted","messages":[{"role":"system","content":"track"},{"role":"user","content":"{\"state\":{}}"}],"tool_choice":{"type":"function","function":{"name":"answer"}},"tools":`+tools(toolCall("answer", `{"track":{}}`))+`}`)
	if !strings.Contains(body, `"finish_reason":"tool_calls"`) || !strings.Contains(body, `"arguments":"{\"track\":\"direct\"}"`) {
		t.Fatalf("unstreamed: %s", body)
	}

	began := time.Now()
	status, header, body := ask(t, srv.URL, `{"model":"scripted","stream":true,"messages":[{"role":"system","content":"loadtest: call=1s 429=1"},{"role":"user","content":"build it"}],"tools":`+tools(toolCall("bash", `{"command":{}}`))+`}`)
	if status != http.StatusTooManyRequests || time.Since(began) < time.Second {
		t.Fatalf("status %d after %s, body %s", status, time.Since(began), body)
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

func TestCanned(t *testing.T) {
	holds[answers.TrackAnswer](t, "track")
	holds[factoryd.ScreenedAnswer](t, "clear")
	holds[factoryd.ThinAnswer](t, "thin")
	holds[answers.ScreeningAnswer](t, "file_screening")
	holds[factoryd.NameAnswer](t, "name")
	holds[factoryd.JudgementAnswer](t, "reason,verdict")
	holds[factoryd.ReviewAnswer](t, "claims,findings,strict_improvement,summary,verdict")
	holds[factoryd.CardEditAnswer](t, "detail,effects,headline,summary")
	holds[answers.MapAnswer](t, "file_map")
	holds[answers.SpecAnswer](t, "file_spec")
	holds[answers.CriteriaAnswer](t, "file_criteria")
	holds[answers.CardsAnswer](t, "file_cards")
	holds[[]gateway.ProofIn](t, "file_proofs")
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
