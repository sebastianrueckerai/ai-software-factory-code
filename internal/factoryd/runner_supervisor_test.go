package factoryd_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A check-in call streams at the project agent's output limit, so a call
// its caller cuts stops at the provider; its cost is the one the gateway
// booked, the stream's usage chunk, and the rung's step adds up what the
// ledger holds. It names the case, the card and the card's session it
// judges, each when its context carries one, so its ledger row carries
// them. An answer cut at its limit names the limit the gateway gave.
func TestACheckinCallCostsWhatTheGatewayBooked(t *testing.T) {
	var named []string
	answer := `data: {"choices":[{"delta":{"content":"looked"}}]}` + "\n\n" + `data: {"choices":[],"usage":{"cost":0.0177}}` + "\n\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Stream    bool `json:"stream"`
			MaxTokens int  `json:"max_tokens"`
		}
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &body); err != nil || !body.Stream || body.MaxTokens != factoryd.OperatorTokens {
			t.Errorf("the request = %s, want a stream at max_tokens %d", raw, factoryd.OperatorTokens)
		}
		named = append(named, r.Header.Get(gateway.HeaderFactoryCase)+" "+r.Header.Get(gateway.HeaderFactoryFor)+" "+r.Header.Get(gateway.HeaderFactorySession))
		w.Header().Set(gateway.HeaderOutputLimit, "9000")
		_, _ = io.WriteString(w, answer+"data: [DONE]\n\n")
	}))
	defer srv.Close()
	g := &factoryd.CheckinGateway{URL: srv.URL, Token: "t"}
	resp, err := g.Call(t.Context(), "t-chat", "big", factoryd.CheckinRequest{System: "s", Input: "i"})
	if err != nil {
		t.Fatal(err)
	}
	if resp.UsageEUR != 0.0177 || resp.Text != "looked" || resp.Cut != 0 {
		t.Fatalf("the call = %+v, want the text looked at 0.0177 EUR", resp)
	}
	ctx := factoryd.ForSession(factoryd.ForCard(factoryd.ForCase(t.Context(), 13310), kernel.Task{ID: "t-card"}), "s-7")
	if _, err := g.Call(ctx, "t-chat", "big", factoryd.CheckinRequest{System: "s", Input: "i"}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"  ", "13310 t-card s-7"}; !slices.Equal(named, want) {
		t.Fatalf("the calls named %q, want %q", named, want)
	}
	answer = `data: {"choices":[{"delta":{"content":"lo"},"finish_reason":"length"}]}` + "\n\n" + `data: {"choices":[],"usage":{"cost":0.05}}` + "\n\n"
	if resp, err := g.Call(t.Context(), "t-chat", "big", factoryd.CheckinRequest{System: "s", Input: "i"}); err != nil || resp.Cut != 9000 || resp.UsageEUR != 0.05 || resp.Text != "" {
		t.Fatalf("the cut call = %+v, %v; want the cut at the gateway's 9000 tokens at 0.05 EUR", resp, err)
	}
}
