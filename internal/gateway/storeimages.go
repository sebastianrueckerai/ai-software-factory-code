package gateway

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// StoreImagesIn is the store_images tool's input.
type StoreImagesIn struct {
	Name string `json:"name" jsonschema:"an image's name or a part of its reference, such as golang or node:24"`
}

// maxStoreLines bounds the list's lines one answer holds.
const maxStoreLines = 10

// storeImages answers the lines of the store's list whose reference holds
// the name, or when none does the lines of the same image name, and for
// each image among them the marker and value line that the template of the
// task's own project writes for it. It reads no other project and nothing
// but public data. Free, for the classes that list it.
func (s *Server) storeImages(c *toolCaller, in StoreImagesIn) *mcp.CallToolResult {
	tool := policy.ToolStoreImages
	if c.task.Status != "running" {
		return s.refuseTool(c, tool, "refused_task_status", "the task is "+c.task.Status)
	}
	if r := s.admitTool(c, tool); r != nil {
		return r
	}
	name := strings.TrimSpace(in.Name)
	if _, after, ok := strings.Cut(name, "}"); ok {
		name = after
	}
	if _, after, ok := strings.Cut(name, "/upstream/"); ok {
		name = after
	}
	if name == "" {
		return s.refuseTool(c, tool, "refused_arguments", "name is required: an image's name or a part of its reference, such as golang or node:24")
	}
	var refs []string
	for _, l := range s.opts.StoreImages {
		if l.Kind == "" || l.Kind == "bootstrap" {
			refs = append(refs, l.Ref)
		}
	}
	b := &strings.Builder{}
	b.WriteString("The factory's image store holds the images of its list. ")
	match := slices.DeleteFunc(slices.Clone(refs), func(ref string) bool { return !strings.Contains(ref, name) })
	if len(match) > 0 {
		fmt.Fprintf(b, "Its lines that match %q:", name)
	} else {
		base := path.Base(imageName(name))
		match = slices.DeleteFunc(slices.Clone(refs), func(ref string) bool { return path.Base(imageName(ref)) != base })
		if len(match) == 0 {
			names := map[string]bool{}
			for _, ref := range refs {
				names[path.Base(imageName(ref))] = true
			}
			fmt.Fprintf(b, "No line matches %q, and none is of the name %s. Its images are of these names: %s.", name, base, strings.Join(slices.Sorted(maps.Keys(names)), ", "))
			s.auditTool(c, tool, "store_images_read", name, &c.task.SpentEUR, nil)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: b.String()}}}
		}
		fmt.Fprintf(b, "No line matches %q. Its lines of the name %s:", name, base)
	}
	for _, ref := range match[:min(len(match), maxStoreLines)] {
		b.WriteString("\n" + ref)
	}
	if len(match) > maxStoreLines {
		fmt.Fprintf(b, "\nAnd %d more: name the image closer.", len(match)-maxStoreLines)
	}
	_, p, _ := c.pv.ProjectOf(c.task.Repository)
	files := c.pv.Templates[p.Template]
	seen := map[string]bool{}
	for _, ref := range match[:min(len(match), maxStoreLines)] {
		image := imageName(ref)
		if seen[image] {
			continue
		}
		seen[image] = true
		if file, line, marker, value, ok := templatePin(files, image); ok {
			fmt.Fprintf(b, "\nYour project's template %s names %s in %s at line %d. Write it the same way:\n%s\n%s", p.Template, image, file, line, marker, value)
		}
	}
	s.auditTool(c, tool, "store_images_read", name, &c.task.SpentEUR, nil)
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: b.String()}}}
}

// imageName is a reference's image name, without its digest and its tag.
func imageName(ref string) string {
	ref, _, _ = strings.Cut(ref, "@")
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		ref = ref[:i]
	}
	return ref
}

// templatePin is the first marker "# pin <key>" of files, in the order of
// their paths, whose key names image, and the line below it, both as the
// file writes them: the marker's line number counts from 1.
func templatePin(files map[string]string, image string) (file string, line int, marker, value string, ok bool) {
	for _, file := range slices.Sorted(maps.Keys(files)) {
		lines := strings.Split(strings.ReplaceAll(files[file], "\r\n", "\n"), "\n")
		for i, text := range lines[:max(0, len(lines)-1)] {
			key, found := strings.CutPrefix(strings.TrimSpace(text), "# pin ")
			if found && !strings.Contains(key, " ") && imageName(key) == image && strings.TrimSpace(lines[i+1]) != "" {
				return file, i + 1, text, lines[i+1], true
			}
		}
	}
	return "", 0, "", "", false
}
