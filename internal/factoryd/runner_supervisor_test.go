package factoryd_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
)

// A check-in call's cost is the one the gateway booked and named in its
// answer's header: the rung's step adds up what the ledger holds.
func TestACheckinCallCostsWhatTheGatewayBooked(t *testing.T) {
	var named []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		named = append(named, r.Header.Get(gateway.HeaderFactoryCase))
		w.Header().Set(gateway.HeaderCost, "0.0177")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"looked"}}],"usage":{"prompt_tokens":12163}}`)
	}))
	defer srv.Close()
	resp, err := (&factoryd.CheckinGateway{URL: srv.URL, Token: "t"}).Call(t.Context(), "t-chat", "big", factoryd.CheckinRequest{System: "s", Input: "i"})
	if err != nil {
		t.Fatal(err)
	}
	if resp.UsageEUR != 0.0177 || resp.Text != "looked" {
		t.Fatalf("the call = %+v, want the text looked at 0.0177 EUR", resp)
	}
	// a call that judges a case names it, so its ledger row carries it
	if _, err := (&factoryd.CheckinGateway{URL: srv.URL, Token: "t"}).Call(factoryd.ForCase(t.Context(), 13310), "t-chat", "big", factoryd.CheckinRequest{System: "s", Input: "i"}); err != nil {
		t.Fatal(err)
	}
	if len(named) != 2 || named[0] != "" || named[1] != "13310" {
		t.Fatalf("the calls named the cases %q, want none, then 13310", named)
	}
}
