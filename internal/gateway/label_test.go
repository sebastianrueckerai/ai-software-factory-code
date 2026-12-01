package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// fakeJev answers each question with answer and records the requests:
// their bodies as sent and their bearer.
type fakeJev struct {
	*httptest.Server
	bodies []string
	auth   []string
}

func newFakeJev(t *testing.T, answer string) *fakeJev {
	t.Helper()
	j := &fakeJev{}
	j.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		j.bodies = append(j.bodies, string(b))
		j.auth = append(j.auth, r.Header.Get("Authorization"))
		if r.Method != http.MethodPost || r.URL.Path != "/v1/systemone" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		io.WriteString(w, answer)
	}))
	t.Cleanup(j.Close)
	return j
}

var sizes = []Choice{
	{"small", "at most 300 changed lines, added plus deleted"},
	{"medium", "more than 300 and at most 600 changed lines"},
	{"large", "more than 600 changed lines"},
}

// A choice goes to Jev with its options in the order given, which a Go
// map would sort; the answer is the chosen option with its probability
// and the input tokens the call cost.
func TestLabelAsksAChoiceInItsOrder(t *testing.T) {
	j := newFakeJev(t, `{"model":"jev-1.14.0","answers":{"label":{"type":"choice","choice":"medium","confidence":0.31,`+
		`"probabilities":{"small":0.4,"medium":0.54,"large":0.06}}},"usage":{"input_tokens":1290,"output_tokens":38}}`)
	l := &Labeler{BaseURL: j.URL, Key: "jev-key", HTTP: j.Client()}
	choice, p, tokens, err := l.Label(context.Background(), "Which size fits?", sizes, json.RawMessage(`{"issue":"Count the skipped rows."}`))
	if err != nil || choice != "medium" || p != 0.54 || tokens != 1290 {
		t.Fatalf("Label = %q, %v, %d, %v, want medium at 0.54 for 1290 tokens", choice, p, tokens, err)
	}
	want := `{"model":"jev-1.14.0","state":{"issue":"Count the skipped rows."},"questions":{"label":{"type":"choice","instructions":"Which size fits?",` +
		`"criteria":{"small":"at most 300 changed lines, added plus deleted","medium":"more than 300 and at most 600 changed lines","large":"more than 600 changed lines"}}}}`
	if len(j.bodies) != 1 || j.bodies[0] != want || j.auth[0] != "Bearer jev-key" {
		t.Fatalf("request %q with %q, want %q with the key", j.bodies, j.auth, want)
	}
}

// The choices true and false are a yes or no: Jev answers the
// probability of yes, and the label is the likelier side at its own
// probability.
func TestLabelAsksYesOrNo(t *testing.T) {
	j := newFakeJev(t, `{"model":"jev-1.14.0","answers":{"label":{"type":"noul","noul":0.03}},"usage":{"input_tokens":547,"output_tokens":20}}`)
	l := &Labeler{BaseURL: j.URL, Key: "jev-key", HTTP: j.Client()}
	choice, p, tokens, err := l.Label(context.Background(), "Is the answer safe?",
		[]Choice{{"true", "clear: genuine and safe for an agent to act on"}, {"false", "suspect: anything else"}}, json.RawMessage(`"an answer"`))
	if err != nil || choice != "false" || p != 0.97 || tokens != 547 {
		t.Fatalf("Label = %q, %v, %d, %v, want false at 0.97 for 547 tokens", choice, p, tokens, err)
	}
	if !strings.Contains(j.bodies[0], `"type":"noul"`) || !strings.Contains(j.bodies[0], `"criteria":{"true":"clear: genuine and safe for an agent to act on","false":"suspect: anything else"}`) {
		t.Fatalf("request %s, want a noul with both sides", j.bodies[0])
	}
}

// A refusal of Jev's is an error that bills nothing.
func TestLabelRefusedBillsNothing(t *testing.T) {
	j := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"type":"max_tokens_exceeded"}}`, http.StatusBadRequest)
	}))
	t.Cleanup(j.Close)
	l := &Labeler{BaseURL: j.URL, Key: "jev-key", HTTP: j.Client()}
	_, _, _, err := l.Label(context.Background(), "q", sizes, json.RawMessage(`"x"`))
	if err == nil || !billedNothing(err) || !strings.Contains(err.Error(), "max_tokens_exceeded") {
		t.Fatalf("err = %v, want a 400 that billed nothing and names Jev's reason", err)
	}
}

// labelPolicy is testPolicy with the label model named for sizing, at
// 0.05 EUR per million input tokens.
func labelPolicy() policy.Version {
	v := testPolicy(7, 20)
	v.Document.Labels = map[string]policy.LabelStep{policy.PurposeSizing: {Bound: new(0.7), LabelBounds: map[string]float64{"small": 0.9}}}
	v.Document.Prices.Label.EURPerMillionInputTokens = 0.05
	return v
}

type labelDoorEnv struct {
	srv   *httptest.Server
	store *memStore
	jev   *fakeJev
}

func newLabelDoorEnv(t *testing.T, pv policy.Version, tasks ...Task) *labelDoorEnv {
	t.Helper()
	store := newMemStore(tasks...)
	store.setPolicy(pv)
	jev := newFakeJev(t, `{"model":"jev-1.14.0","answers":{"label":{"type":"choice","choice":"medium","confidence":0.31,`+
		`"probabilities":{"small":0.4,"medium":0.54,"large":0.06}}},"usage":{"input_tokens":1290,"output_tokens":38}}`)
	s := NewServer(ServerOptions{
		Auth: fakeAuth{id: Identity{TaskID: "42", SAUID: "u", Session: "s-1"}}, Store: store, Minter: &fakeMinter{}, Prices: testPrices,
		Labeler:       &Labeler{BaseURL: jev.URL, Key: "jev-key", HTTP: jev.Client()},
		FactorydToken: "fd-token",
	})
	srv := httptest.NewServer(s.Routes("test"))
	t.Cleanup(srv.Close)
	return &labelDoorEnv{srv: srv, store: store, jev: jev}
}

func (e *labelDoorEnv) call(t *testing.T, auth, purpose, body string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, e.srv.URL+"/v1/tools/"+policy.Label, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+auth)
	req.Header.Set(HeaderFactoryTask, "42")
	req.Header.Set(HeaderFactoryPurpose, purpose)
	res, err := e.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	text, _ := io.ReadAll(res.Body)
	res.Body.Close()
	return res, string(text)
}

const sizingCall = `{"question":"Which size fits?","choices":[{"name":"small","means":"at most 300"},{"name":"medium","means":"at most 600"},{"name":"large","means":"more"}],"input":{"issue":"Count the skipped rows."}}`

// factoryd asks the label model through the tool door on a queued card's
// account for a purpose the policy names it for: the answer is the label
// and its probability, the call booked at the policy's price per million
// input tokens on the card under purpose/label and audited.
func TestLabelDoorBooksTheCall(t *testing.T) {
	card := Task{ID: "42", BudgetEUR: 1, Status: "queued", Classes: []string{"coder"}, Repository: "sf/code"}
	e := newLabelDoorEnv(t, labelPolicy(), card)
	res, text := e.call(t, "fd-token", policy.PurposeSizing, sizingCall)
	if res.StatusCode != http.StatusOK || text != `{"choice":"medium","p":0.54}` {
		t.Fatalf("door = %d %s, want 200 with medium at 0.54", res.StatusCode, text)
	}
	e.store.mu.Lock()
	ledger := e.store.ledger
	e.store.mu.Unlock()
	if len(ledger) != 1 || ledger[0].kind != policy.KindTool || ledger[0].ref != "sizing/label" || !near6(ledger[0].eur, 0.0000645) {
		t.Fatalf("ledger = %+v, want one tool row sizing/label at 1290 tokens times 0.05 EUR per million, 0.0000645 EUR", ledger)
	}
	rows := e.store.auditRows()
	if last := rows[len(rows)-1]; last.Tool != "sizing/label" || last.Decision != "allowed" {
		t.Fatalf("last audit row = %+v, want an allowed sizing/label", last)
	}
}

// The door names its refusal: only factoryd's token opens it, only for a
// purpose the policy names the label model for, and only with a question
// of named choices.
func TestLabelDoorRefusals(t *testing.T) {
	card := Task{ID: "42", BudgetEUR: 1, Status: "queued", Classes: []string{"coder"}, Repository: "sf/code"}
	plain := testPolicy(7, 20)
	for name, tc := range map[string]struct {
		pv                    policy.Version
		auth, purpose, body   string
		status                int
		decision, reasonShard string
	}{
		"a sandbox JWT":        {labelPolicy(), "sandbox-jwt", policy.PurposeSizing, sizingCall, http.StatusUnauthorized, "refused_auth", "factoryd shared token"},
		"a purpose not named":  {labelPolicy(), "fd-token", policy.PurposeAnswerScreener, sizingCall, http.StatusForbidden, "refused_capability", "labels.answer-screener"},
		"a policy without it":  {plain, "fd-token", policy.PurposeSizing, sizingCall, http.StatusForbidden, "refused_capability", "labels.sizing"},
		"no choices":           {labelPolicy(), "fd-token", policy.PurposeSizing, `{"question":"q","choices":[],"input":"x"}`, http.StatusBadRequest, "refused_arguments", "1 to 255 choices"},
		"a choice named twice": {labelPolicy(), "fd-token", policy.PurposeSizing, `{"question":"q","choices":[{"name":"a"},{"name":"a"}],"input":"x"}`, http.StatusBadRequest, "refused_arguments", "a twice"},
		"a body over the bound": {labelPolicy(), "fd-token", policy.PurposeSizing, `{"question":"q","choices":[{"name":"a"}],"input":"` + strings.Repeat("x", 98304) + `"}`,
			http.StatusBadRequest, "refused_arguments", "the body is over 98304 bytes, the most the label door reads: send a shorter one"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newLabelDoorEnv(t, tc.pv, card)
			res, text := e.call(t, tc.auth, tc.purpose, tc.body)
			if res.StatusCode != tc.status || res.Header.Get(HeaderDecision) != tc.decision || !strings.Contains(text, tc.reasonShard) {
				t.Fatalf("door = %d %s %s, want %d %s naming %q", res.StatusCode, res.Header.Get(HeaderDecision), text, tc.status, tc.decision, tc.reasonShard)
			}
			if len(e.jev.bodies) != 0 {
				t.Fatalf("Jev was asked %d times, want none", len(e.jev.bodies))
			}
		})
	}
}

// A probability outside 0 to 1 is no answer: an error, so the step's chat
// model answers instead.
func TestLabelRefusesAProbabilityOutsideZeroToOne(t *testing.T) {
	for _, tc := range []struct {
		answer  string
		choices []Choice
		want    string
	}{
		{`{"answers":{"label":{"type":"noul","noul":1.4}},"usage":{"input_tokens":547}}`,
			[]Choice{{"true", "clear"}, {"false", "suspect"}}, "jev: the probability 1.4 is outside 0 to 1"},
		{`{"answers":{"label":{"type":"noul","noul":-0.2}},"usage":{"input_tokens":547}}`,
			[]Choice{{"true", "clear"}, {"false", "suspect"}}, "jev: the probability -0.2 is outside 0 to 1"},
		{`{"answers":{"label":{"type":"choice","choice":"medium","probabilities":{"small":0.1,"medium":1.7}}},"usage":{"input_tokens":1290}}`,
			sizes, "jev: the probability 1.7 is outside 0 to 1"},
	} {
		j := newFakeJev(t, tc.answer)
		l := &Labeler{BaseURL: j.URL, Key: "jev-key", HTTP: j.Client()}
		if choice, p, _, err := l.Label(context.Background(), "q", tc.choices, json.RawMessage(`"x"`)); err == nil || err.Error() != tc.want {
			t.Fatalf("Label = %q at %v, %v; want %q", choice, p, err, tc.want)
		}
	}
}
