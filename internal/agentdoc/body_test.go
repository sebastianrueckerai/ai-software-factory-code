package agentdoc

import (
	"testing"
)

// ParseBody reads the envelope the renderer labels: which model alias, which
// knobs, which messages, which tools.
func TestParseBodyReadsTheSupervisorEnvelope(t *testing.T) {
	raw := []byte(`{"model":"big","max_tokens":1000,"response_format":{"type":"json_object"},"messages":[{"role":"system","content":"sys"},{"role":"user","content":"usr"}]}`)
	b, err := ParseBody(raw)
	if err != nil {
		t.Fatal(err)
	}
	if b.Model != "big" || b.MaxTokens != 1000 || b.ResponseFormat != "json_object" || b.Stream {
		t.Fatalf("envelope fields, got %+v", b)
	}
	if len(b.Messages) != 2 || b.Messages[0].Role != "system" || b.Messages[0].Content != "sys" || b.Messages[1].Content != "usr" {
		t.Fatalf("messages, got %+v", b.Messages)
	}
}

// The vision call's user content is a structured part list, not a string.
func TestParseBodyReadsStructuredContent(t *testing.T) {
	raw := []byte(`{"model":"vision","stream":true,"messages":[{"role":"user","content":[{"type":"text","text":"what is this"},{"type":"image_url","image_url":{"url":"data:image/png;base64,aGk="}}]}]}`)
	b, err := ParseBody(raw)
	if err != nil {
		t.Fatal(err)
	}
	m := b.Messages[0]
	if m.Content != "" || len(m.Parts) != 2 {
		t.Fatalf("structured content comes as parts, got %+v", m)
	}
	if m.Parts[0].Type != "text" || m.Parts[0].Text != "what is this" {
		t.Fatalf("text part, got %+v", m.Parts[0])
	}
	if m.Parts[1].Type != "image_url" || m.Parts[1].ImageURL != "data:image/png;base64,aGk=" {
		t.Fatalf("image part, got %+v", m.Parts[1])
	}
}
