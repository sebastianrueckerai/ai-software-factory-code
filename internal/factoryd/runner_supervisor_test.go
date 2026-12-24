package factoryd_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A check-in call streams at the output limit its request asks, so a call
// its caller cuts stops at the provider; its cost is the one the gateway
// booked, the stream's usage chunk, and the rung's step adds up what the
// ledger holds. It names the case and the card it judges, each when its
// context carries one, so its ledger row carries them. An answer cut at its limit names the limit the gateway gave.
func TestACheckinCallCostsWhatTheGatewayBooked(t *testing.T) {
	var named []string
	answer := `data: {"choices":[{"delta":{"content":"looked"}}]}` + "\n\n" + `data: {"choices":[],"usage":{"cost":0.0177}}` + "\n\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Stream    bool `json:"stream"`
			MaxTokens int  `json:"max_tokens"`
		}
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &body); err != nil || !body.Stream || body.MaxTokens != 6516 {
			t.Errorf("the request = %s, want a stream at max_tokens 6516", raw)
		}
		named = append(named, r.Header.Get(gateway.HeaderFactoryCase)+" "+r.Header.Get(gateway.HeaderFactoryFor))
		w.Header().Set(gateway.HeaderOutputLimit, "9000")
		_, _ = io.WriteString(w, answer+"data: [DONE]\n\n")
	}))
	defer srv.Close()
	g := &factoryd.CheckinGateway{URL: srv.URL, Token: "t"}
	resp, err := g.Call(t.Context(), "t-chat", "big", factoryd.CheckinRequest{System: "s", Input: "i", Tokens: 6516})
	if err != nil {
		t.Fatal(err)
	}
	if resp.UsageEUR != 0.0177 || resp.Text != "looked" || resp.Cut != 0 {
		t.Fatalf("the call = %+v, want the text looked at 0.0177 EUR", resp)
	}
	ctx := factoryd.ForCard(factoryd.ForCase(t.Context(), 13310), kernel.Task{ID: "t-card"})
	if _, err := g.Call(ctx, "t-chat", "big", factoryd.CheckinRequest{System: "s", Input: "i", Tokens: 6516}); err != nil {
		t.Fatal(err)
	}
	if want := []string{" ", "13310 t-card"}; !slices.Equal(named, want) {
		t.Fatalf("the calls named %q, want %q", named, want)
	}
	answer = `data: {"choices":[{"delta":{"content":"lo"},"finish_reason":"length"}]}` + "\n\n" + `data: {"choices":[],"usage":{"cost":0.05,"completion_tokens_details":{"reasoning_tokens":8500}}}` + "\n\n"
	if resp, err := g.Call(t.Context(), "t-chat", "big", factoryd.CheckinRequest{System: "s", Input: "i", Tokens: 6516}); err != nil || resp.Cut != 9000 || resp.Thinking != 8500 || resp.UsageEUR != 0.05 || resp.Text != "" {
		t.Fatalf("the cut call = %+v, %v; want the cut at the gateway's 9000 tokens, 8500 of them thinking, at 0.05 EUR", resp, err)
	}
}

// The gateway books a call after it streamed the call's [DONE], as its
// handler ends: a check-in call returns only once its answer has ended, so
// a read of the ledger after the call finds the call's row.
func TestACheckinCallReturnsOnceTheGatewayBookedIt(t *testing.T) {
	var booked atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"looked"}}]}`+"\n\n"+`data: {"choices":[],"usage":{"cost":0.01}}`+"\n\ndata: [DONE]\n\n")
		w.(http.Flusher).Flush()
		time.Sleep(200 * time.Millisecond)
		booked.Store(true)
	}))
	defer srv.Close()
	g := &factoryd.CheckinGateway{URL: srv.URL, Token: "t"}
	if _, err := g.Call(t.Context(), "t-chat", "big", factoryd.CheckinRequest{System: "s", Input: "i", Tokens: 6516}); err != nil {
		t.Fatal(err)
	}
	if !booked.Load() {
		t.Fatal("the call returned before the gateway's handler booked it")
	}
}

// stalled is a transport whose call streams said, then nothing until its
// request's context ends; with said empty it never answers at all.
type stalled struct{ said string }

func (s stalled) RoundTrip(r *http.Request) (*http.Response, error) {
	if s.said == "" {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: &stallBody{ctx: r.Context(), said: s.said}}, nil
}

// stallBody reads said once, then waits for ctx to end.
type stallBody struct {
	ctx  context.Context
	said string
}

func (b *stallBody) Read(p []byte) (int, error) {
	if b.said != "" {
		n := copy(p, b.said)
		b.said = b.said[n:]
		return n, nil
	}
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func (b *stallBody) Close() error { return nil }

// A check-in call after a cut asks low thinking depth, and one before it
// names none. A call its own timeout cuts says so, its 6516 tokens at 36
// a second and 19 s for its start being 3m20s, a DeadlineExceeded beneath:
// after its stream carried reasoning, the model thought past its time
// (CutByTimeout); with nothing streamed, the provider did not answer.
func TestACheckinCallNamesItsDepthAndItsTimeout(t *testing.T) {
	var efforts []any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		efforts = append(efforts, body["reasoning_effort"])
		_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"looked"}}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	g := &factoryd.CheckinGateway{URL: srv.URL, Token: "t"}
	for _, low := range []bool{false, true} {
		if _, err := g.Call(t.Context(), "t-chat", "big", factoryd.CheckinRequest{System: "s", Input: "i", Low: low}); err != nil {
			t.Fatal(err)
		}
	}
	if want := []any{nil, "low"}; !slices.Equal(efforts, want) {
		t.Fatalf("reasoning_effort %v, want %v", efforts, want)
	}
	for _, tc := range []struct {
		said, err string
		thought   bool
	}{
		{`data: {"choices":[{"delta":{"reasoning_content":"the review says 413"}}]}` + "\n\n", "the model did not answer within 3m20s", true},
		{"", `the model sent nothing within 3m20s: Post "http://gateway/v1/chat/completions": context deadline exceeded`, false},
	} {
		synctest.Test(t, func(t *testing.T) {
			g := &factoryd.CheckinGateway{URL: "http://gateway", Token: "t", HTTP: &http.Client{Transport: stalled{said: tc.said}}}
			_, err := g.Call(context.Background(), "t-chat", "big", factoryd.CheckinRequest{System: "s", Input: "i", Tokens: 6516})
			if err == nil || err.Error() != tc.err || !errors.Is(err, context.DeadlineExceeded) || factoryd.CutByTimeout(err) != tc.thought {
				t.Fatalf("err %v; want %q, thought past its time %t", err, tc.err, tc.thought)
			}
		})
	}
}
