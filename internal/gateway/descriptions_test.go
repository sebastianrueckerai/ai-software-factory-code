package gateway

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// maxGatewayDescription is the most words a gateway tool's description
// holds: what the tool does, what it takes and what it costs.
const maxGatewayDescription = 45

// Every tool the gateway can list, for a caller whose class allows each one
// and whose project runs in a namespace, says what it does in at most 45
// words.
func TestGatewayDescriptionsAreCapped(t *testing.T) {
	caps := map[string]policy.ToolCap{}
	for _, tool := range slices.Concat(policy.PaidTools, policy.FreeTools) {
		caps[tool] = policy.ToolCap{}
	}
	pv := &policy.Version{Tree: policy.Tree{
		Document: policy.Document{Classes: map[string]policy.Class{"all": {Tools: caps}}},
		Projects: map[string]policy.ProjectConfig{"code": {Repository: "sf/code", Namespaces: []string{"code"}}},
	}}
	// step coding carries the four coding skills, so manual takes its topics
	c := &toolCaller{pv: pv, task: Task{ID: "t-1", Classes: []string{"all"}, Repository: "sf/code"}, step: "coding"}
	server, client := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := NewServer(ServerOptions{Cloud: &Cloud{}}).toolServer(c).Connect(ctx, server, nil); err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, client, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	res, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := len(policy.PaidTools) + len(policy.FreeTools); len(res.Tools) != want {
		t.Fatalf("the gateway lists %d tools, want every one of the %d", len(res.Tools), want)
	}
	for _, tl := range res.Tools {
		if n := len(strings.Fields(tl.Description)); n > maxGatewayDescription {
			t.Errorf("%s: its description holds %d words, want at most %d", tl.Name, n, maxGatewayDescription)
		}
	}
}

// The session tools say the situation first and the gain second, and
// file_repro when to call it; their limits live in the refusals.
func TestSessionToolDescriptions(t *testing.T) {
	want := map[string]string{
		policy.ToolDelegate:         "Found work this card does not need, but someone should do? File it here as a new card, move on. A cheaper model builds it after your card merges.",
		policy.ToolDigest:           "File too long to read whole? Ask one question about it here. Small model reads it - only the answer enters your context.",
		policy.ToolRequestInfo:      "Issue lacks a fact only its author knows? Ask the author here, do not guess. Say what you tried, what you need.",
		policy.ToolAnalyzeImage:     "Image in the issue or your work? Vision model describes it - say what to look for.",
		policy.ToolWebSearch:        "Repository and module proxy do not settle a library's current behaviour? Search the web here.",
		policy.ToolWebScrape:        "A page holds the answer - changelog, docs, an error's explanation? Fetch it as markdown.",
		policy.ToolEscalate:         "Decision or access you cannot settle yourself? Ask here with 2 to 5 choices. Your session ends. Higher levels answer, up to a human, and the card goes on.",
		policy.ToolRequestCut:       "You see more work than one card should carry? Say why, name 2 to 5 parts. Your work is pushed, the planner makes cards for the rest.",
		policy.ToolRequestClose:     "Card needs no change, because its fault is gone or its work is already on main? Say why, show the evidence. The check-in reads your record, then closes the card or tells you to go on.",
		policy.ToolRequestTool:      "Check needs a program the sandbox lacks? Name its Debian package and why. Your work is pushed, the sandbox's image gets the program, the card starts again.",
		policy.ToolDeploymentHealth: "Pod of this project crashing or restarting? Read the deployment's state: pods, restarts, last terminations, the hour's events.",
		policy.ToolManual:           "Learn about the factory you work in: the card flow, the card states, the gates and how a plan becomes a feature.",
		policy.ToolFileRepro: "Call it before you end when an alert filed this card, or when you fixed a fault no command shows. " +
			"File `command`, the command that shows the fault, or `not_reproduced`, the fault in words. The gate reads this session's last filing. Your session goes on.",
	}
	caps := map[string]policy.ToolCap{}
	for _, tool := range slices.Concat(policy.PaidTools, policy.FreeTools) {
		caps[tool] = policy.ToolCap{}
	}
	pv := &policy.Version{Tree: policy.Tree{
		Document: policy.Document{Classes: map[string]policy.Class{"all": {Tools: caps}}},
		Projects: map[string]policy.ProjectConfig{"code": {Repository: "sf/code", Namespaces: []string{"code"}}},
	}}
	c := &toolCaller{pv: pv, task: Task{ID: "t-1", Classes: []string{"all"}, Repository: "sf/code"}}
	server, client := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := NewServer(ServerOptions{Cloud: &Cloud{}}).toolServer(c).Connect(ctx, server, nil); err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, client, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	res, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, tl := range res.Tools {
		got[tl.Name] = tl.Description
	}
	for tool, text := range want {
		if got[tool] != text {
			t.Errorf("%s: description %q, want %q", tool, got[tool], text)
		}
	}
}
