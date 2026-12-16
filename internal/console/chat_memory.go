package console

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// memoryRead is one place of new_card's memory: a range of a file the
// conversation read with file, and why the card's work needs it.
type memoryRead struct {
	Path string `json:"path"`
	From int    `json:"from"`
	To   int    `json:"to"`
	Why  string `json:"why"`
}

// memoryParam is new_card's memory parameter.
var memoryParam = map[string]any{"type": "array", "maxItems": answers.MaxMapPlaces,
	"description": "places this thread read with file that the card needs",
	"items": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"path", "from", "to", "why"},
		"properties": map[string]any{
			"path": str("the file's path, as file read it"),
			"from": map[string]any{"type": "integer", "minimum": 1, "description": "the range's first line"},
			"to":   map[string]any{"type": "integer", "minimum": 1, "description": "the range's last line"},
			"why":  str("one line: what the card's work needs from this place")}}}

// chatMemory is new_card's memory as code memory places: each read must
// name a file this conversation read with file. Its excerpt is the range
// read again at that read's ref.
func (t *turn) chatMemory(reads []memoryRead) ([]answers.Place, error) {
	if len(reads) == 0 {
		return nil, nil
	}
	refs, err := t.fileReads()
	if err != nil {
		return nil, err
	}
	var out []answers.Place
	for i, m := range reads {
		p := path.Clean(strings.TrimLeft(m.Path, "/"))
		ref, ok := refs[p]
		switch {
		case !ok:
			return nil, refuse(http.StatusConflict, fmt.Sprintf("memory place %d: this conversation did not read %s with file. Read it with file first, or leave the place out.", i+1, m.Path))
		case m.From < 1 || m.To < m.From:
			return nil, refuse(http.StatusBadRequest, fmt.Sprintf("memory place %d: from %d and to %d name no range: name from at or before to.", i+1, m.From, m.To))
		case strings.TrimSpace(m.Why) == "":
			return nil, refuse(http.StatusBadRequest, fmt.Sprintf("memory place %d: why is empty: say in one line what the card's work needs from %s.", i+1, p))
		}
		route, err := rawRoute(t.p.Repository, p, ref)
		if err != nil {
			return nil, err
		}
		var raw []byte
		if err := t.c.as(t.r.Context(), t.a.s, http.MethodGet, route, nil, http.StatusOK, &raw); err != nil {
			return nil, &forgejoRefusal{what: "read the file", err: err}
		}
		lines := splitLines(raw)
		if m.To > len(lines) {
			return nil, refuse(http.StatusBadRequest, fmt.Sprintf("memory place %d: %s at %s has %d lines, so to %d is past its end.", i+1, p, ref, len(lines), m.To))
		}
		out = append(out, answers.Place{Path: p, From: m.From, To: m.To, Why: textutil.Truncate(strings.Join(strings.Fields(m.Why), " "), answers.MaxPlaceWhy),
			Excerpt: textutil.Truncate(strings.Join(lines[m.From-1:m.To], "\n"), answers.MaxExcerpt)})
	}
	return out, nil
}

// fileReads are the files this conversation read with file, each with the
// ref of its newest read.
func (t *turn) fileReads() (map[string]string, error) {
	rows, err := t.c.cfg.Chat.ChatMessages(t.r.Context(), t.p.Repository, t.owner, t.conv, chatContextMax)
	if err != nil {
		return nil, err
	}
	refs := map[string]string{}
	for _, row := range append(rows, messenger.ChatMessage{ToolCalls: t.calls}) {
		for _, c := range row.ToolCalls {
			var in toolInput
			if c.Name != "file" || strings.HasPrefix(c.Result, "Refused: ") || json.Unmarshal([]byte(c.Arguments), &in) != nil || in.Path == "" {
				continue
			}
			refs[path.Clean(strings.TrimLeft(in.Path, "/"))] = cmp.Or(in.Ref, "main")
		}
	}
	return refs, nil
}
