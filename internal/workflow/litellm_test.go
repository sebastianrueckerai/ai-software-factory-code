package workflow_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// BlockTaskKeys blocks the card's keys and spares the factoryd slot key.
func TestBlockTaskKeysSparesTheSlotKey(t *testing.T) {
	blocked := []string{}
	mux := http.NewServeMux()
	mux.HandleFunc("/key/list", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") != "1" {
			json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{}, "total_pages": 1})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{
			{"token": "k1", "blocked": false, "metadata": map[string]any{"task_id": "t1900"}},
			{"token": "k2", "blocked": false, "metadata": map[string]any{"task_id": "t1900"}},
			{"token": "k3", "blocked": false, "metadata": map[string]any{"slot": "factoryd"}},
		}, "total_pages": 1})
	})
	mux.HandleFunc("/key/block", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		if keys, ok := body["keys"].([]any); ok {
			for _, k := range keys {
				blocked = append(blocked, k.(string))
			}
		} else if tok, ok := body["token"].(string); ok {
			blocked = append(blocked, tok)
		} else {
			blocked = append(blocked, fmt.Sprint(body))
		}
		json.NewEncoder(w).Encode(map[string]string{"key": "blocked"})
	})
	url := ""
	lite := httptest.NewServer(mux)
	t.Cleanup(lite.Close)
	url = lite.URL
	l := &factoryd.LiteLLMAdmin{BaseURL: url, MasterKey: "mk"}

	n, err := l.BlockTaskKeys(context.Background(), cardID)
	if err != nil {
		t.Fatalf("BlockTaskKeys: %v", err)
	}
	if n != 2 {
		t.Fatalf("blocked = %d, want the card's two keys", n)
	}
	for _, tok := range blocked {
		if tok == "k3" {
			t.Fatalf("blocked = %v, want the factoryd slot key left live", blocked)
		}
	}
}
