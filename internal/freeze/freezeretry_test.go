package freeze_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

const gatewayToken = "gateway-token"

// switchRig is the retry switch over the rig's watcher and the real gateway on the same database.
type switchRig struct {
	*rig
	sw *factoryd.RetrySwitch
	gw *httptest.Server
}

// newSwitchRig has the gateway serving POST /v1/hold/clear from its own store on the rig's database.
func newSwitchRig(t *testing.T, repos ...string) *switchRig {
	t.Helper()
	r := newRig(t, repos...)
	gs, err := gateway.OpenStore(context.Background(), schematest.DSN(t, "freeze"))
	if err != nil {
		t.Fatal(err)
	}
	srv := gateway.NewServer(gateway.ServerOptions{Store: gs, FactorydToken: gatewayToken})
	gw := httptest.NewServer(srv.Routes("test"))
	t.Cleanup(gw.Close)
	return &switchRig{rig: r, gw: gw, sw: &factoryd.RetrySwitch{Freeze: r.w, GatewayURL: gw.URL, Token: gatewayToken, HTTP: gw.Client()}}
}

// resumeRows are the class_resumed rows of the events table, oldest first, as "repository/task".
func resumeRows(t *testing.T, r *rig) []string {
	t.Helper()
	rows, err := r.s.DB().QueryContext(context.Background(), `SELECT repository || '/' || COALESCE(task_id, '') FROM events WHERE kind = 'class_resumed' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// A press that its state or its gateway refuses moves nothing and names the state and the fitting action:
// a card that is no freeze card, a missing card, a done card, a card that resumed on its own and closes
// itself, a watcher with no Signal, a store that cannot read the card, a gateway that refuses the token
// or does not answer.
func TestARetryPressThatIsRefusedMovesNothingAndNamesWhatFits(t *testing.T) {
	ctx := context.Background()
	noFreeze := func(t *testing.T, err error, want string) {
		t.Helper()
		var no factoryd.ErrNoFreeze
		if !errors.As(err, &no) || err.Error() != want {
			t.Fatalf("the press = %v, want the no-freeze refusal %q", err, want)
		}
	}
	frozenRig := func(t *testing.T) (*switchRig, kernel.Task) {
		r := newSwitchRig(t, "sf/acme")
		create(t, r.s, agent("t1", "sf/acme", "running", "big"))
		r.frozen("sf/acme", "big", 2*time.Hour)
		r.check()
		return r, r.cardOf("sf/acme", "big")
	}

	t.Run("a work card, a missing card and a done card", func(t *testing.T) {
		r, card := frozenRig(t)
		noFreeze(t, r.sw.RetryFreeze(ctx, "t1", "sebastian", kernel.ViaButton),
			"t1 is no freeze card: the retry switch ends a provider freeze from the class's open freeze card, and Retry files a failed card again")
		noFreeze(t, r.sw.RetryFreeze(ctx, "nobody", "sebastian", kernel.ViaButton),
			"no card nobody stands: the retry switch ends a provider freeze from the class's open freeze card")
		if err := r.sw.RetryFreeze(ctx, card.ID, "sebastian", kernel.ViaButton); err != nil {
			t.Fatalf("the press: %v", err)
		}
		noFreeze(t, r.sw.RetryFreeze(ctx, card.ID, "sebastian", kernel.ViaButton),
			fmt.Sprintf("the freeze of #%d ended, the card is done: nothing waits for a retry, and a new limit on the class opens a freeze card again", card.IssueNumber))
	})

	t.Run("a card that resumed on its own", func(t *testing.T) {
		r, card := frozenRig(t)
		r.at(30 * time.Minute)
		r.resumed("sf/acme", "big")
		r.check()
		closesAt := r.now.Add(5 * time.Minute).UTC().Format(time.RFC3339)
		want := fmt.Sprintf("the big class resumed on its own and #%d closes itself at %s: nothing waits for a retry, its frozen cards wake once the class has run for five minutes, and a new limit opens a freeze card again", card.IssueNumber, closesAt)
		noFreeze(t, r.sw.RetryFreeze(ctx, card.ID, "sebastian", kernel.ViaButton), want)
		if len(resumeRows(t, r.rig)) != 1 || len(r.woken()) != 0 {
			t.Fatalf("the refused press moved something: rows %q, woken %q", resumeRows(t, r.rig), r.woken())
		}
	})

	t.Run("a store that cannot read", func(t *testing.T) {
		r, card := frozenRig(t)
		r.fail("Task", 1)
		if err := r.sw.RetryFreeze(ctx, card.ID, "sebastian", kernel.ViaButton); !errors.Is(err, errInjected) || !strings.HasPrefix(err.Error(), "read card "+card.ID+": ") {
			t.Fatalf("a press with an unreadable card = %v, want the read error", err)
		}
		r.fail("ListFrozenCards", 1)
		if err := r.sw.RetryFreeze(ctx, card.ID, "sebastian", kernel.ViaButton); !errors.Is(err, errInjected) || !strings.HasPrefix(err.Error(), "list the big class's frozen cards: ") {
			t.Fatalf("a press with unreadable frozen cards = %v, want the list error", err)
		}
		if got := resumeRows(t, r.rig); len(got) != 0 || r.card(card.ID).Status != "waiting-human" || len(r.woken()) != 0 {
			t.Fatalf("a read that failed moved something: rows %q, woken %q", got, r.woken())
		}
	})

	t.Run("a watcher with no Signal", func(t *testing.T) {
		r, card := frozenRig(t)
		r.w.Signal = nil
		if err := r.sw.RetryFreeze(ctx, card.ID, "sebastian", kernel.ViaButton); err == nil || !strings.Contains(err.Error(), "no Signal") {
			t.Fatalf("a press without Signal = %v, want the no-Signal refusal", err)
		}
		if got := resumeRows(t, r.rig); len(got) != 0 || r.card(card.ID).Status != "waiting-human" {
			t.Fatalf("the refused press moved something: rows %q", got)
		}
	})

	t.Run("a gateway that refuses or is gone", func(t *testing.T) {
		r, card := frozenRig(t)
		sandbox := *r.sw
		sandbox.Token = "sandbox-t1"
		var status *factoryd.StatusError
		if err := sandbox.RetryFreeze(ctx, card.ID, "sebastian", kernel.ViaButton); !errors.As(err, &status) || status.Code != http.StatusUnauthorized ||
			!strings.HasPrefix(err.Error(), "end the big class's freeze: ") {
			t.Fatalf("the press without the factoryd token = %v, want the door's 401", err)
		}
		gone := *r.sw
		gone.GatewayURL = "http://127.0.0.1:1"
		if err := gone.RetryFreeze(ctx, card.ID, "sebastian", kernel.ViaButton); err == nil || !strings.HasPrefix(err.Error(), "end the big class's freeze: ") {
			t.Fatalf("the press with no gateway = %v, want the end-the-freeze error", err)
		}
		if got := resumeRows(t, r.rig); len(got) != 0 || len(r.woken()) != 0 || r.card(card.ID).Status != "waiting-human" {
			t.Fatalf("a refused gateway moved something: rows %q, woken %q", got, r.woken())
		}
	})
}

// agent is a work card of status that holds classes.
func agent(id, repository, status string, classes ...string) kernel.Task {
	return kernel.Task{ID: id, Kind: "agent", Track: policy.TrackDirect, Status: status, Repository: repository, RequiredCapabilities: classes}
}

// cancelAfterClear is a transport that cancels the press's context once the gateway answered the hold's
// clear, as a browser's disconnect or the chat stream's end does.
type cancelAfterClear struct {
	next   http.RoundTripper
	cancel context.CancelFunc
}

func (c cancelAfterClear) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := c.next.RoundTrip(r)
	if err == nil && strings.HasSuffix(r.URL.Path, "/v1/hold/clear") {
		c.cancel()
	}
	return resp, err
}
