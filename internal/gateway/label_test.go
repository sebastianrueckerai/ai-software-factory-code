package gateway_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"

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

// labelPolicy is testPolicy with the label model named for the track step, at
// 0.05 EUR per million input tokens.
func labelPolicy() policy.Version {
	v := testPolicy(7, 20)
	v.Document.Labels = map[string]policy.LabelStep{policy.PurposeTrack: {Bound: new(0.7), LabelBounds: map[string]float64{"direct": 0.9}}}
	v.Document.Prices.Label.EURPerMillionInputTokens = 0.05
	return v
}

type labelDoorEnv struct {
	srv   *httptest.Server
	store *memStore
	jev   *fakeJev
}

func newLabelDoorEnv(t *testing.T, pv policy.Version, tasks ...gateway.Task) *labelDoorEnv {
	t.Helper()
	store := newMemStore(tasks...)
	store.setPolicy(pv)
	jev := newFakeJev(t, `{"model":"jev-1.14.0","answers":{"label":{"type":"choice","choice":"plan","confidence":0.31,`+
		`"probabilities":{"direct":0.46,"plan":0.54}}},"usage":{"input_tokens":1290,"output_tokens":38}}`)
	s := gateway.NewServer(gateway.ServerOptions{
		Auth: fakeAuth{id: gateway.Identity{TaskID: "42", SAUID: "u", Session: "s-1"}}, Store: store, Minter: &fakeMinter{}, Prices: testPrices,
		Labeler:       &gateway.Labeler{BaseURL: jev.URL, Key: "jev-key", HTTP: jev.Client()},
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
	req.Header.Set(gateway.HeaderFactoryTask, "42")
	req.Header.Set(gateway.HeaderFactoryPurpose, purpose)
	res, err := e.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	text, _ := io.ReadAll(res.Body)
	res.Body.Close()
	return res, string(text)
}

const trackCall = `{"question":"Which track fits?","choices":[{"name":"direct","means":"at once"},{"name":"plan","means":"planned first"}],"input":{"issue":"Count the skipped rows."}}`

// factoryd asks the label model through the tool door on a queued card's account for a policy
// purpose. The answer is the label and its probability, and the call is booked at the policy's
// price on the card under purpose/label and audited.
func TestLabelDoorBooksTheCall(t *testing.T) {
	card := gateway.Task{ID: "42", BudgetEUR: 1, Status: "queued", Classes: []string{"coder"}, Repository: "sf/code"}
	e := newLabelDoorEnv(t, labelPolicy(), card)
	res, text := e.call(t, "fd-token", policy.PurposeTrack, trackCall)
	if res.StatusCode != http.StatusOK || text != `{"choice":"plan","p":0.54}` {
		t.Fatalf("door = %d %s, want 200 with plan at 0.54", res.StatusCode, text)
	}
	e.store.mu.Lock()
	ledger := e.store.ledger
	e.store.mu.Unlock()
	if len(ledger) != 1 || ledger[0].kind != policy.KindTool || ledger[0].ref != "track/label" || !near6(ledger[0].eur, 0.0000645) {
		t.Fatalf("ledger = %+v, want one tool row track/label at 1290 tokens times 0.05 EUR per million, 0.0000645 EUR", ledger)
	}
	rows := e.store.auditRows()
	if last := rows[len(rows)-1]; last.Tool != "track/label" || last.Decision != "allowed" || last.HoldEUR == nil || *last.HoldEUR <= 0 {
		t.Fatalf("last audit row = %+v, want an allowed track/label holding a worst case above zero", last)
	}
}

// The door names its refusal: only factoryd's token opens it, only for a
// purpose the policy names the label model for, and only with a question
// of named choices.
func TestLabelDoorRefusals(t *testing.T) {
	card := gateway.Task{ID: "42", BudgetEUR: 1, Status: "queued", Classes: []string{"coder"}, Repository: "sf/code"}
	plain := testPolicy(7, 20)
	for name, tc := range map[string]struct {
		pv                    policy.Version
		auth, purpose, body   string
		status                int
		decision, reasonShard string
	}{
		"a sandbox JWT":        {labelPolicy(), "sandbox-jwt", policy.PurposeTrack, trackCall, http.StatusUnauthorized, "refused_auth", "factoryd shared token"},
		"a purpose not named":  {labelPolicy(), "fd-token", policy.PurposeAnswerScreener, trackCall, http.StatusForbidden, "refused_capability", "labels.answer-screener"},
		"a policy without it":  {plain, "fd-token", policy.PurposeTrack, trackCall, http.StatusForbidden, "refused_capability", "labels.track"},
		"no choices":           {labelPolicy(), "fd-token", policy.PurposeTrack, `{"question":"q","choices":[],"input":"x"}`, http.StatusBadRequest, "refused_arguments", "1 to 255 choices"},
		"a choice named twice": {labelPolicy(), "fd-token", policy.PurposeTrack, `{"question":"q","choices":[{"name":"a"},{"name":"a"}],"input":"x"}`, http.StatusBadRequest, "refused_arguments", "a twice"},
		"a body over the bound": {labelPolicy(), "fd-token", policy.PurposeTrack, `{"question":"q","choices":[{"name":"a"}],"input":"` + strings.Repeat("x", 98304) + `"}`,
			http.StatusBadRequest, "refused_arguments", "the body is over 98304 bytes, the most the label door reads: send a shorter one"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newLabelDoorEnv(t, tc.pv, card)
			res, text := e.call(t, tc.auth, tc.purpose, tc.body)
			if res.StatusCode != tc.status || res.Header.Get(gateway.HeaderDecision) != tc.decision || !strings.Contains(text, tc.reasonShard) {
				t.Fatalf("door = %d %s %s, want %d %s naming %q", res.StatusCode, res.Header.Get(gateway.HeaderDecision), text, tc.status, tc.decision, tc.reasonShard)
			}
			if len(e.jev.bodies) != 0 {
				t.Fatalf("Jev was asked %d times, want none", len(e.jev.bodies))
			}
		})
	}
}
