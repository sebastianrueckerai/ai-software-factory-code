package workflow_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// callBack is a recording backend for the Forgejo and LiteLLM APIs the
// completion talks to.
type callBack struct {
	forgejoCalls []string
	liteCalls    []string
	spend        float64
	failsRevokes bool
	tokens       []map[string]any
}

func (b *callBack) srv(t *testing.T) string {
	t.Helper()
	mux := http.NewServeMux()
	if b.tokens == nil {
		b.tokens = []map[string]any{
			{"id": 77, "name": "task-t1900"},
			{"id": 78, "name": "task-t1900-base"},
			{"id": 79, "name": "someone else's token"},
		}
	}
	mux.HandleFunc("/api/v1/users/factory-bot/tokens", func(w http.ResponseWriter, r *http.Request) {
		b.forgejoCalls = append(b.forgejoCalls, "GET "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("page") > "1" {
			w.Write([]byte("[]"))
			return
		}
		json.NewEncoder(w).Encode(b.tokens)
	})
	mux.HandleFunc("DELETE /api/v1/users/factory-bot/tokens/", func(w http.ResponseWriter, r *http.Request) {
		if b.failsRevokes {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"forbidden"}`)
			return
		}
		b.forgejoCalls = append(b.forgejoCalls, "DELETE "+r.URL.Path)
		id := 0
		fmt.Sscanf(r.URL.Path, "/api/v1/users/factory-bot/tokens/%d", &id)
		for i, tok := range b.tokens {
			if tok["id"] == id {
				b.tokens = append(b.tokens[:i], b.tokens[i+1:]...)
				break
			}
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/key/list", func(w http.ResponseWriter, r *http.Request) {
		b.liteCalls = append(b.liteCalls, "GET /key/list")
		if r.URL.Query().Get("page") != "1" {
			json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{}, "total_pages": 1})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{
			{"token": "k1", "blocked": false, "spend": b.spend, "metadata": map[string]any{"task_id": "t1900"}},
			{"token": "k2", "blocked": false, "spend": 100, "metadata": map[string]any{"slot": "factoryd"}},
		}, "total_pages": 1})
	})
	mux.HandleFunc("/key/block", func(w http.ResponseWriter, r *http.Request) {
		b.liteCalls = append(b.liteCalls, "POST /key/block")
		json.NewEncoder(w).Encode(map[string]string{"key": "blocked"})
	})
	mux.HandleFunc("/spend/task", func(w http.ResponseWriter, r *http.Request) {
		b.liteCalls = append(b.liteCalls, "GET /spend/task")
		json.NewEncoder(w).Encode(map[string]any{"spend": b.spend})
	})
	lite := httptest.NewServer(mux)
	t.Cleanup(lite.Close)
	return lite.URL
}

// completion is the card's completion over the world's store and the fake
// backends.
func completion(t *testing.T, back *callBack) *factoryd.Completion {
	t.Helper()
	g := newCardWorld(t, nil)
	url := back.srv(t)
	return &factoryd.Completion{
		Store:   g.pg,
		Forgejo: &forge.Forgejo{BaseURL: url, PublicURL: "https://git.example", BotUser: "factory-bot", BotPassword: "bot-pw"},
		LiteLLM: &factoryd.LiteLLMAdmin{BaseURL: url, MasterKey: "mk"},
	}
}

// The end closes the card's spend, blocks its keys and revokes its tokens
// before done: the move to closing stores the end, the revocations run by
// name, and the key is blocked last.
func TestCompleteClosesSpendBlocksKeysRevokesTokensThenDones(t *testing.T) {
	back := &callBack{spend: 6.5}
	c := completion(t, back)

	if err := c.Complete(context.Background(), cardID, "done", "done", "pull request merged"); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	task, _, err := c.Store.Task(context.Background(), cardID)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != "done" {
		t.Fatalf("status = %q, want done", task.Status)
	}
	if len(back.forgejoCalls) != 4 ||
		back.forgejoCalls[2] != "DELETE /api/v1/users/factory-bot/tokens/77" ||
		back.forgejoCalls[3] != "DELETE /api/v1/users/factory-bot/tokens/78" {
		t.Fatalf("forgejo calls = %v, want the card's two tokens revoked by name and nobody else's", back.forgejoCalls)
	}
	if back.liteCalls[len(back.liteCalls)-1] != "POST /key/block" {
		t.Fatalf("lite calls = %v, want the key blocked last", back.liteCalls)
	}
}

// A revocation that fails leaves the card closing: the end is stored with
// its move there, the error comes back, and the retry ends it.
func TestAFailedRevocationStaysClosing(t *testing.T) {
	back := &callBack{failsRevokes: true}
	c := completion(t, back)

	if err := c.Complete(context.Background(), cardID, "done", "done", "pull request merged"); err == nil {
		t.Fatal("Complete: want the revocation's error back")
	}
	task, _, err := c.Store.Task(context.Background(), cardID)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != "closing" {
		t.Fatalf("status = %q, want closing", task.Status)
	}
	back.failsRevokes = false
	if err := c.Complete(context.Background(), cardID, "done", "done", "pull request merged"); err != nil {
		t.Fatalf("retry Complete: %v", err)
	}
}

// SettleSpend raises a finished task's spend to the gateway's figure and
// never lowers it inside the window.
func TestSettleSpendRaisesNeverLowers(t *testing.T) {
	g := newCardWorld(t, func(task *kernel.Task) {
		task.Status = "done"
		task.SpentEUR = 2
		task.CreatedAt = time.Now().UTC().Add(-factoryd.SpendSettleWindow / 2)
	})
	back := &callBack{spend: 7.25}
	url := back.srv(t)
	c := &factoryd.Completion{Store: g.pg, Forgejo: &forge.Forgejo{BaseURL: url, BotUser: "factory-bot", BotPassword: "bot-pw"}, LiteLLM: &factoryd.LiteLLMAdmin{BaseURL: url, MasterKey: "mk"}}

	if n, err := c.SettleSpend(context.Background()); err != nil || n == 0 {
		t.Fatalf("SettleSpend: n=%d err=%v, want the card raised", n, err)
	}
	task, _, err := c.Store.Task(context.Background(), cardID)
	if err != nil {
		t.Fatal(err)
	}
	if task.SpentEUR < 7.25 {
		t.Fatalf("spent = %v, want the gateway's 7.25", task.SpentEUR)
	}

	back.spend = 3
	if _, err := c.SettleSpend(context.Background()); err != nil {
		t.Fatalf("SettleSpend: %v", err)
	}
	if task, _, err = c.Store.Task(context.Background(), cardID); err != nil {
		t.Fatal(err)
	}
	if task.SpentEUR < 7.25 {
		t.Fatalf("spent = %v after the gateway reported 3, want the 7.25 kept", task.SpentEUR)
	}
}

// finishedCard is the card done three hours ago, past the settle window,
// its spend unsettled, over keys: its completion over the world's store.
func finishedCard(t *testing.T, keys *fakeKeys) *factoryd.Completion {
	t.Helper()
	g := newCardWorld(t, func(task *kernel.Task) { task.Status = "done" })
	if _, err := g.pg.DB().ExecContext(t.Context(), `UPDATE tasks SET finished_at = now() - interval '3 hours' WHERE id = $1`, cardID); err != nil {
		t.Fatal(err)
	}
	return &factoryd.Completion{Store: g.pg, LiteLLM: keys.admin(t)}
}

// The final settlement sets the card to its keys' 0.875 EUR, read in one
// list, and deletes its two blocked keys; its live factoryd key stays for
// the gateway that caches it.
func TestTheFinalSettlementDeletesTheCardsBlockedKeys(t *testing.T) {
	keys := cardKeys()
	keys[1]["blocked"], keys[4]["blocked"] = true, true
	f := &fakeKeys{keys: keys}
	c := finishedCard(t, f)
	if n, err := c.SettleSpend(t.Context()); err != nil || n != 1 {
		t.Fatalf("SettleSpend = %d, %v; want the card settled", n, err)
	}
	task, _, err := c.Store.Task(t.Context(), cardID)
	if err != nil || task.SpentEUR != 0.875 {
		t.Fatalf("the card's spend = %v, %v; want its keys' 0.875", task.SpentEUR, err)
	}
	want := []string{cardKeyList, "POST /key/delete"}
	if got := f.seen(); !slices.Equal(got, want) {
		t.Fatalf("requests = %q, want %q", got, want)
	}
	var left []string
	for _, k := range f.keys {
		left = append(left, k["token"].(string))
	}
	if want := []string{"o1", "o2", "o3", "o4", "k3", "o5", "o6"}; !slices.Equal(left, want) {
		t.Fatalf("keys left = %v, want %v", left, want)
	}
}

// A key minted without an alias is named while its task is unsettled, so
// its spend counts at the final settlement, and deleted once blocked under
// a settled task or a task the store does not hold; one with an alias, and
// a live one of no unsettled task, stay as they are. The first walk leaves
// the keys read by their metadata; the last, with nothing left to do,
// reads them by alias from then on, which finds the card's three.
func TestNameKeysNamesTheUnsettledAndDeletesTheSettledBlocked(t *testing.T) {
	f := &fakeKeys{keys: []map[string]any{
		liteKey("a1b2c3d4e5f60718293a", cardID, "agent", "", true, 0.5),
		liteKey("f0e1d2c3b4a596870000", cardID, "factoryd", "", false, 0.25),
		liteKey("gone1", "t-removed", "agent", "", true, 1),
		liteKey("live1", "t-removed", "factoryd", "", false, 1),
		liteKey("named", cardID, "agent", cardID+"/agent/b1", true, 0.125),
	}}
	c := finishedCard(t, f)
	c.LiteLLM.PageSize = 2 // the walk reads three pages
	c.LiteLLM.AliasesOnly.Store(false)
	named, deleted, err := c.NameKeys(t.Context(), false)
	if err != nil || named != 2 || deleted != 1 || c.LiteLLM.AliasesOnly.Load() {
		t.Fatalf("NameKeys = %d named, %d deleted, %v, aliases only %v; want 2, 1 and not yet", named, deleted, err, c.LiteLLM.AliasesOnly.Load())
	}
	var aliases []string
	for _, k := range f.keys {
		aliases = append(aliases, k["token"].(string)+" "+k["key_alias"].(string))
	}
	want := []string{"a1b2c3d4e5f60718293a t1900/agent/a1b2c3d4e5f60718", "f0e1d2c3b4a596870000 t1900/factoryd/f0e1d2c3b4a59687",
		"live1 ", "named t1900/agent/b1"}
	if !slices.Equal(aliases, want) {
		t.Fatalf("keys = %q, want %q", aliases, want)
	}
	if named, deleted, err = c.NameKeys(t.Context(), true); err != nil || named+deleted != 0 || !c.LiteLLM.AliasesOnly.Load() {
		t.Fatalf("the last NameKeys = %d named, %d deleted, %v, aliases only %v; want none and aliases only", named, deleted, err, c.LiteLLM.AliasesOnly.Load())
	}
	if spend, err := c.LiteLLM.TaskSpend(t.Context(), cardID); err != nil || spend != 0.875 {
		t.Fatalf("the card's spend after the naming = %v, %v; want all three keys' 0.875", spend, err)
	}
}

// A card reopened after its settlement keeps what its deleted keys spent.
// The first settlement books 0.875 and deletes k1 and k2 (0.75). The card
// is reopened and spends 0.1 more on a new key k9 in a call the gateway
// could not book, and ends again: LiteLLM holds k3's 0.125 and k9's 0.1,
// and with the 0.75 of the deleted keys the card stands at 0.975, the
// 0.875 and the 0.1, not at 0.225.
func TestAReopenedCardKeepsTheSpendOfItsDeletedKeys(t *testing.T) {
	ctx := t.Context()
	keys := cardKeys()
	keys[1]["blocked"], keys[4]["blocked"] = true, true
	f := &fakeKeys{keys: keys}
	c := finishedCard(t, f)
	if _, err := c.SettleSpend(ctx); err != nil {
		t.Fatal(err)
	}
	pg := c.Store.(*factoryd.PGStore)
	if err := pg.TransitionTask(ctx, cardID, []string{"done"}, "queued"); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.DB().ExecContext(ctx, `UPDATE tasks SET status = 'done', finished_at = now() - interval '3 hours' WHERE id = $1`, cardID); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.keys = append(f.keys, liteKey("k9", cardID, "agent", cardID+"/agent/b9", true, 0.1))
	f.mu.Unlock()
	if _, err := c.SettleSpend(ctx); err != nil {
		t.Fatal(err)
	}
	task, _, err := c.Store.Task(ctx, cardID)
	if err != nil || math.Abs(task.SpentEUR-0.975) > 1e-9 {
		t.Fatalf("the reopened card's spend = %v, %v; want 0.975", task.SpentEUR, err)
	}
}
