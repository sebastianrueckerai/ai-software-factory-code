package workflow_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// fakeKeys is LiteLLM's key API over keys, as litellm 1.108.27 answers
// it: /key/list in pages of its size, filtered by key_alias as a case-insensitive
// substring under substring_matching=true; block, delete and update by
// hash. It records every request.
type fakeKeys struct {
	mu       sync.Mutex
	keys     []map[string]any
	requests []string
}

func (f *fakeKeys) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.Method+" "+r.URL.RequestURI())
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	switch r.URL.Path {
	case "/key/list":
		q := r.URL.Query()
		var match []map[string]any
		for _, k := range f.keys {
			alias, _ := k["key_alias"].(string)
			if want := q.Get("key_alias"); want != "" && (q.Get("substring_matching") != "true" || !strings.Contains(strings.ToLower(alias), strings.ToLower(want))) {
				continue
			}
			match = append(match, k)
		}
		page, _ := strconv.Atoi(q.Get("page"))
		size, _ := strconv.Atoi(q.Get("size"))
		pages := slices.Collect(slices.Chunk(match, max(1, size)))
		var keys []map[string]any
		if page >= 1 && page <= len(pages) {
			keys = pages[page-1]
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys, "total_pages": max(1, len(pages))})
	case "/key/block":
		for _, k := range f.keys {
			if k["token"] == body["key"] {
				k["blocked"] = true
			}
		}
	case "/key/update":
		for _, k := range f.keys {
			if k["token"] == body["key"] {
				k["key_alias"] = body["key_alias"]
			}
		}
	case "/key/delete":
		gone, _ := body["keys"].([]any)
		f.keys = slices.DeleteFunc(f.keys, func(k map[string]any) bool { return slices.Contains(gone, k["token"]) })
	}
}

// admin is factoryd's client of f once every key has its alias.
func (f *fakeKeys) admin(t *testing.T) *factoryd.LiteLLMAdmin {
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	a := &factoryd.LiteLLMAdmin{BaseURL: srv.URL, MasterKey: "mk"}
	a.AliasesOnly.Store(true)
	return a
}

func (f *fakeKeys) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

// liteKey is a key of task with alias, blocked or not, at spend.
func liteKey(token, task, slot, alias string, blocked bool, spend float64) map[string]any {
	return map[string]any{"token": token, "key_alias": alias, "blocked": blocked, "spend": spend,
		"metadata": map[string]any{"task_id": task, "slot": slot}}
}

// cardKeys are the card's two agent keys and its factoryd key among six
// keys of other tasks, one of them xt1900, whose alias holds the card's.
func cardKeys() []map[string]any {
	return []map[string]any{
		liteKey("o1", "t1", "agent", "t1/agent/a1", true, 1),
		liteKey("k1", cardID, "agent", cardID+"/agent/b1", false, 0.5),
		liteKey("o2", "t2", "agent", "t2/agent/a2", true, 1),
		liteKey("o3", "t3", "agent", "t3/agent/a3", true, 1),
		liteKey("k2", cardID, "agent", cardID+"/agent/b2", false, 0.25),
		liteKey("o4", "t4", "agent", "t4/agent/a4", true, 1),
		liteKey("k3", cardID, "factoryd", cardID+"/factoryd/b3", false, 0.125),
		liteKey("o5", "xt1900", "agent", "xt1900/agent/a5", false, 1),
		liteKey("o6", "t6", "agent", "t6/agent/a6", true, 1),
	}
}

const cardKeyList = "GET /key/list?key_alias=t1900%2F&page=1&return_full_object=true&size=100&substring_matching=true"

// BlockTaskKeys asks LiteLLM for the card's keys alone, in one request,
// and blocks its two agent keys, sparing the factoryd slot key and the key
// of xt1900 that the alias filter also matches.
func TestBlockTaskKeysAsksForTheCardsKeysAlone(t *testing.T) {
	f := &fakeKeys{keys: cardKeys()}
	n, err := f.admin(t).BlockTaskKeys(context.Background(), cardID)
	if err != nil {
		t.Fatalf("BlockTaskKeys: %v", err)
	}
	if n != 2 {
		t.Fatalf("blocked = %d, want the card's two agent keys", n)
	}
	want := []string{cardKeyList, "POST /key/block", "POST /key/block"}
	if got := f.seen(); !slices.Equal(got, want) {
		t.Fatalf("requests = %q, want %q", got, want)
	}
	var blocked []string
	for _, k := range f.keys {
		if k["blocked"] == true {
			blocked = append(blocked, k["token"].(string))
		}
	}
	if want := []string{"o1", "k1", "o2", "o3", "k2", "o4", "o6"}; !slices.Equal(blocked, want) {
		t.Fatalf("blocked keys = %v, want %v", blocked, want)
	}
}

// Until the last walk named the keys, a key the gateway of the release
// before minted without an alias is the card's by its metadata: one list of
// every key finds u1 beside k1, BlockTaskKeys blocks both, and TaskSpend
// counts 0.5 + 0.25. By alias alone u1 is out of reach, 0.25.
func TestAKeyWithoutAnAliasIsTheCardsUntilTheLastWalk(t *testing.T) {
	ctx := context.Background()
	keys := func() []map[string]any {
		return []map[string]any{liteKey("u1", cardID, "agent", "", false, 0.5), liteKey("k1", cardID, "agent", cardID+"/agent/b1", false, 0.25),
			liteKey("o1", "t1", "agent", "", false, 1)}
	}
	f := &fakeKeys{keys: keys()}
	a := f.admin(t)
	a.AliasesOnly.Store(false)
	if n, err := a.BlockTaskKeys(ctx, cardID); err != nil || n != 2 {
		t.Fatalf("BlockTaskKeys = %d, %v; want u1 and k1", n, err)
	}
	all := "GET /key/list?page=1&return_full_object=true&size=100"
	if got, want := f.seen(), []string{all, "POST /key/block", "POST /key/block"}; !slices.Equal(got, want) {
		t.Fatalf("requests = %q, want %q", got, want)
	}
	if blocked := f.keys[2]["blocked"]; blocked != false {
		t.Fatal("another task's key was blocked")
	}
	f.keys = keys()
	if spend, err := a.TaskSpend(ctx, cardID); err != nil || spend != 0.75 {
		t.Fatalf("TaskSpend = %v, %v; want 0.75", spend, err)
	}
	a.AliasesOnly.Store(true)
	if spend, err := a.TaskSpend(ctx, cardID); err != nil || spend != 0.25 {
		t.Fatalf("TaskSpend by alias = %v, %v; want k1's 0.25", spend, err)
	}
}

// TaskSpend sums the card's three keys, 0.5 + 0.25 + 0.125, in one request.
func TestTaskSpendAsksForTheCardsKeysAlone(t *testing.T) {
	f := &fakeKeys{keys: cardKeys()}
	spend, err := f.admin(t).TaskSpend(context.Background(), cardID)
	if err != nil || spend != 0.875 {
		t.Fatalf("TaskSpend = %v, %v; want 0.875", spend, err)
	}
	if got := f.seen(); !slices.Equal(got, []string{cardKeyList}) {
		t.Fatalf("requests = %q, want the one list", got)
	}
}
