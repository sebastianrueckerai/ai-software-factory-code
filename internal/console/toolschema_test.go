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

// coreTools are the project agent's 46 core tools, rareTools the 35 behind
// tool_schema and attachedTools the 3 an attachment brings, each in
// policy.ChatTools order.
var (
	coreTools = []string{"manual", "new_card", "edit", "escalate", "ask", "find_cards", "card", "history", "card_step", "board_digest", "costs", "diff", "plan",
		"pr", "file", "tree", "grep", "outline", "uses", "web_search", "web_scrape", "research", "session", "session_steps", "session_step", "session_search",
		"comment", "tell_card", "retry", "request_changes", "approve_merge", "deny_merge", "answer_criteria", "close", "give_room", "hold_card", "release_hold",
		"read_doc", "notes_read", "notes_write", "active_threads", "chat_search", "inbox", "watch_card", "unwatch_card", "set_timer"}
	rareTools = []string{"board", "ci", "alerts", "deployment_health", "inspect", "cluster_facts", "code_stats", "resources", "settings", "policy", "project_images",
		"promote_resource", "release_resource", "request_image", "answer", "rerun_checks", "set_accent", "invite", "github_export", "github_sync", "set_dependency",
		"replan", "set_pool", "write_doc", "show_doc", "set_autonomy", "routines", "routine_write", "routine_delete", "routine_run", "routine_skip",
		"attach_analysis", "hand_up", "board_view", "board_view_reset"}
	attachedTools = []string{"analyze_image", "read_attachment", "summarize_attachment"}
)

// The three tiers split the chat's tools: 46 + 35 + 3 = 84, the 86 tools
// less steer and card_history.
func TestTiersPartitionTheChatTools(t *testing.T) {
	tiers := chatTiers()
	inOrder := func(names []string) []string {
		return slices.DeleteFunc(slices.Clone(policy.ChatTools), func(n string) bool { return !slices.Contains(names, n) })
	}
	equal(t, "core", inOrder(tiers.Chat), coreTools)
	equal(t, "rare", inOrder(tiers.Rare), rareTools)
	equal(t, "attached", inOrder(tiers.Attached), attachedTools)
	if n := len(tiers.Chat) + len(tiers.Rare) + len(tiers.Attached); n != 84 || len(policy.ChatTools) != 84 {
		t.Errorf("the tiers hold %d tools and policy.ChatTools %d, want 84 each", n, len(policy.ChatTools))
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

// A rare tool called before its schema is fetched is refused with the call
// that fetches it, before its arguments are read.
func TestRareCallBeforeFetchIsRefused(t *testing.T) {
	_, events := newAgentRig(t).turn(t, [][]string{{call(1, "board", `not json`)}, {say("ok")}})
	name, _, result := toolEvent(t, events[0])
	equal(t, "the refusal", []string{name, result}, []string{"board",
		`Refused: board is a rare tool and its schema is not in this thread. Call tool_schema with name "board", then call board.`})
}

// The document tools are offered only where the project names a document
// repository: read_doc among the core tools and the researcher's, write_doc
// and show_doc in tool_schema's index.
func TestTheDocumentToolsStandWhereTheProjectNamesADocumentRepository(t *testing.T) {
	for _, docs := range []string{"", "sf/docs"} {
		t.Run("doc_repo "+docs, func(t *testing.T) {
			r, _, g := newChatRig(t)
			r.ledger.chat = &policy.ChatConfig{DocRepo: docs}
			ck, s := r.loggedIn(t)
			g.replies = [][]string{{call(1, "research", `{"ask":"what holds the cache plan?"}`)}, {say("ok")}}
			chatPost(t, r, ck, s, chatPath, url.Values{"message": {"what is open?"}})
			calls := g.calls()
			var index string
			for _, tool := range calls[0]["tools"].([]any) {
				if f := tool.(map[string]any)["function"].(map[string]any); f["name"] == ToolSchemaName {
					index = f["description"].(string)
				}
			}
			offered := docs != ""
			equal(t, "the offer", []bool{slices.Contains(toolNames(calls[0]), "read_doc"), strings.Contains(index, "\nwrite_doc: "),
				strings.Contains(index, "\nshow_doc: "), slices.Contains(toolNames(g.researchCalls[0]), "read_doc")}, []bool{offered, offered, offered, offered})
		})
	}
}

// The answer tool's action takes return_test beside drop_promise, and its
// holdouts argument names the extra promises of both and of settle.
func TestTheAnswerToolTakesTheSendBackOfATest(t *testing.T) {
	i := slices.IndexFunc(tools, func(tool chatTool) bool { return tool.name == "answer" })
	props := tools[i].def(false).Parameters.(map[string]any)["properties"].(map[string]any)
	if actions := props["action"].(map[string]any)["enum"].([]string); !slices.Contains(actions, "return_test") || !slices.Contains(actions, "drop_promise") {
		t.Errorf("answer's actions = %q, want return_test and drop_promise among them", actions)
	}
	args := props["args"].(map[string]any)["properties"].(map[string]any)
	equal(t, "holdouts", args["holdouts"], map[string]any{"type": "array", "items": map[string]any{"type": "integer"},
		"description": "extra promises by number: those drop_promise drops, those return_test sends back, or every one of the ask, which settle keeps"})
}
