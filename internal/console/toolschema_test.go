package console

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// coreTools are the project agent's 46 core tools, rareTools the 32 behind
// tool_schema and attachedTools the 3 an attachment brings, each in
// policy.ChatTools order.
var (
	coreTools = []string{"manual", "new_card", "edit", "escalate", "ask", "find_cards", "card", "history", "card_step", "board_digest", "costs", "diff", "plan",
		"pr", "file", "tree", "grep", "outline", "uses", "web_search", "web_scrape", "research", "session", "session_steps", "session_step", "session_search",
		"comment", "tell_card", "retry", "request_changes", "approve_merge", "deny_merge", "answer_criteria", "close", "give_room", "hold_card", "release_hold",
		"read_doc", "notes_read", "notes_write", "active_threads", "chat_search", "inbox", "watch_card", "unwatch_card", "set_timer"}
	rareTools = []string{"board", "ci", "alerts", "deployment_health", "cluster_facts", "resources", "settings", "policy", "project_images",
		"promote_resource", "release_resource", "request_image", "answer", "rerun_checks", "set_accent", "invite", "github_export", "github_sync", "set_dependency",
		"replan", "set_pool", "write_doc", "show_doc", "set_autonomy", "routines", "routine_write", "routine_delete", "routine_run", "routine_skip",
		"attach_analysis", "board_view", "board_view_reset"}
	attachedTools = []string{"analyze_image", "read_attachment", "summarize_attachment"}
)

// The three tiers split the chat's tools: 46 + 32 + 3 = 81, the 83 tools
// less steer and card_history.
func TestTiersPartitionTheChatTools(t *testing.T) {
	tiers := chatTiers()
	inOrder := func(names []string) []string {
		return slices.DeleteFunc(slices.Clone(policy.ChatTools), func(n string) bool { return !slices.Contains(names, n) })
	}
	equal(t, "core", inOrder(tiers.Chat), coreTools)
	equal(t, "rare", inOrder(tiers.Rare), rareTools)
	equal(t, "attached", inOrder(tiers.Attached), attachedTools)
	if n := len(tiers.Chat) + len(tiers.Rare) + len(tiers.Attached); n != 81 || len(policy.ChatTools) != 81 {
		t.Errorf("the tiers hold %d tools and policy.ChatTools %d, want 81 each", n, len(policy.ChatTools))
	}
	all := slices.Concat(tiers.Chat, tiers.Rare, tiers.Attached)
	slices.Sort(all)
	if want := slices.Sorted(slices.Values(policy.ChatTools)); !slices.Equal(all, want) {
		t.Errorf("the tiers' union = %q, want policy.ChatTools %q", all, want)
	}
}

// agentRig is the chat's rig with alice, who holds every role, logged in
// on the code project.
type agentRig struct {
	r  *rig
	g  *chatGateway
	ck *http.Cookie
	s  *session
}

func newAgentRig(t *testing.T) agentRig {
	t.Helper()
	r, _, g := newChatRig(t)
	members(r)
	ck, s := memberLogin(t, r, "alice")
	return agentRig{r, g, ck, s}
}

// turn sends alice's message with files, the model answering replies, and
// answers the requests of this turn and the stream.
func (a agentRig) turn(t *testing.T, replies [][]string, files ...testFile) ([]map[string]any, []string) {
	t.Helper()
	before := len(a.g.calls())
	a.g.replies = replies
	var events []string
	if len(files) > 0 {
		_, events, _ = chatPostDocs(t, a.r, a.ck, a.s, chatPath, url.Values{"message": {"what is open?"}}, files...)
	} else {
		_, events, _ = chatPost(t, a.r, a.ck, a.s, chatPath, url.Values{"message": {"what is open?"}})
	}
	return a.g.calls()[before:], events
}

// requestTools are a request's tools by name, and their names in order.
func requestTools(t *testing.T, req map[string]any) ([]string, map[string]map[string]any) {
	t.Helper()
	var names []string
	byName := map[string]map[string]any{}
	for _, d := range req["tools"].([]any) {
		f := d.(map[string]any)["function"].(map[string]any)
		names = append(names, f["name"].(string))
		byName[f["name"].(string)] = f
	}
	return names, byName
}

// indexLines are tool_schema's description lines after its head.
func indexLines(t *testing.T, tools map[string]map[string]any) []string {
	t.Helper()
	d, ok := tools[ToolSchemaName]
	if !ok {
		t.Fatal("the request offers no tool_schema")
	}
	lines := strings.Split(d["description"].(string), "\n")
	equal(t, "the index's head", lines[0], "Fetch the full schema of one tool below, then call it.")
	return lines[1:]
}

// toolEvent is a stream's tool line: the tool, its arguments and its result.
func toolEvent(t *testing.T, line string) (string, any, string) {
	t.Helper()
	data, ok := strings.CutPrefix(line, "tool ")
	if !ok {
		t.Fatalf("%q is no tool line", line)
	}
	var e struct {
		Name      string `json:"name"`
		Arguments any    `json:"arguments"`
		Result    string `json:"result"`
	}
	if err := json.Unmarshal([]byte(data), &e); err != nil {
		t.Fatal(err)
	}
	return e.Name, e.Arguments, e.Result
}

// A fresh thread with no attachment offers the 46 core tools and
// tool_schema, 47, and no rare or attached tool.
func TestOfferedHoldsTheCoreAndToolSchema(t *testing.T) {
	calls, _ := newAgentRig(t).turn(t, [][]string{{say("ok")}})
	names, _ := requestTools(t, calls[0])
	equal(t, "the tools", names, append(slices.Clone(coreTools), ToolSchemaName))
}

// A fetched schema is the tool's whole function JSON. It joins the tool
// list on the turn's next call and on a later turn read from the stored
// rows, and leaves the index.
func TestToolSchemaFetchesAndRemembers(t *testing.T) {
	a := newAgentRig(t)
	calls, events := a.turn(t, [][]string{{call(1, ToolSchemaName, `{"name":"board"}`)}, {say("ok")}})
	board, _ := a.r.c.chatTool("board")
	def, _ := json.Marshal(board.def(false))
	name, args, result := toolEvent(t, events[0])
	equal(t, "the fetch", []any{name, args, result}, []any{ToolSchemaName, map[string]any{"name": "board"}, string(def)})
	later, _ := a.turn(t, [][]string{{say("ok")}})
	for i, req := range append(calls[1:], later...) {
		names, byName := requestTools(t, req)
		if !slices.Contains(names, "board") {
			t.Fatalf("request %d offers no board after its fetch: %q", i, names)
		}
		equal(t, "board's parameters", byName["board"]["parameters"], map[string]any{"type": "object", "properties": map[string]any{}})
		index := indexLines(t, byName)
		if len(index) != 31 || slices.ContainsFunc(index, func(l string) bool { return strings.HasPrefix(l, "board: ") }) {
			t.Errorf("request %d's index holds %d lines, want the 31 others", i, len(index))
		}
	}
	names, _ := requestTools(t, calls[0])
	if slices.Contains(names, "board") {
		t.Error("the request before the fetch offers board")
	}
}

// A rare tool called before its schema is fetched is refused with the call
// that fetches it, before its arguments are read.
func TestRareCallBeforeFetchIsRefused(t *testing.T) {
	_, events := newAgentRig(t).turn(t, [][]string{{call(1, "board", `not json`)}, {say("ok")}})
	name, _, result := toolEvent(t, events[0])
	equal(t, "the refusal", []string{name, result}, []string{"board",
		`Refused: board is a rare tool and its schema is not in this thread. Call tool_schema with name "board", then call board.`})
}
