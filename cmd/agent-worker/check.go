//go:build unix

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

const (
	checkCommand = "bash check changed"
	// checkLimit bounds the check at one hand-in, its fix among it: with the
	// kill's grace under policy.DetectorOpenCall's 900 s, past which the
	// supervisor reads an open call as a hung one
	checkLimit = 840 * time.Second
	// a failed check's text in the session stays within the bash tool's
	// bounds
	maxCheckLines = 2000
	maxCheckBytes = 51200
)

// fixMode matches a check script whose modes line names fix.
var fixMode = regexp.MustCompile(`(?m)^# modes:(.*[ \t])?fix([ \t]|$)`)

// repoCheck runs the check of the repository at dir at a session's
// hand-in, within limit.
type repoCheck struct {
	dir   string
	limit time.Duration
	tree  func(context.Context) (string, error) // the work tree's id
	emit  func(harness.Event)
	log   func(string, ...any)
	// judged is the tree the last run left
	judged string
}

// handIn is a failed check's output with what to do next, "" for one that
// passed or gave no verdict, for a repository with no check file and for
// the tree the last run left. The two events are those of a tool call
// named check, which factoryd's supervision and session time read.
func (c *repoCheck) handIn(ctx context.Context) string {
	path := filepath.Join(c.dir, worker.CheckFile)
	if fi, err := os.Stat(path); err != nil || !fi.Mode().IsRegular() || c.unchanged(ctx) || ctx.Err() != nil {
		return ""
	}
	out, err := os.CreateTemp("", "check-*.log")
	if err != nil {
		c.log("hand-in: check: %v", err)
		return ""
	}
	defer out.Close()
	keep := false
	defer func() {
		if !keep {
			os.Remove(out.Name()) // #nosec G104 -- a removal that fails leaves a temp file
		}
	}()

	began := time.Now()
	call := fmt.Sprintf("check_%d", began.UnixNano())
	c.emit(harness.Event{Time: began, Kind: harness.EventToolRunning, Detail: map[string]any{
		"call_id": call, "tool": "check", "started": began.UnixMilli(), "args": map[string]any{}}})
	if script, _ := os.ReadFile(path); fixMode.Match(script) { // #nosec G304 -- the check file of the session's own clone
		_, _ = runGroup(ctx, c.dir, nil, c.limit, nil, "bash", worker.CheckFile, "fix")
	}
	exit, err := runGroup(ctx, c.dir, nil, c.limit-time.Since(began), out, "bash", worker.CheckFile, "changed")
	took := time.Since(began)
	seconds := int(took.Round(time.Second) / time.Second)
	first, last, size := ends(out)

	detail := map[string]any{"call_id": call, "tool": "check", "command": checkCommand, "status": "completed",
		"output": worker.OutputTail(last), "duration_ms": took.Milliseconds(), "bytes": size}
	why := ""
	switch {
	case err == nil:
		detail["exit"] = exit
	case ctx.Err() != nil:
		why = fmt.Sprintf("stopped after %ds: no verdict", seconds)
	case errors.Is(err, context.DeadlineExceeded):
		why = fmt.Sprintf("stopped at the limit after %ds: no verdict", seconds)
	default:
		why = fmt.Sprintf("could not run: %v", err)
	}
	if why != "" {
		detail["output"] = why + "\n" + worker.OutputTail(last)
	}
	c.emit(harness.Event{Time: time.Now(), Kind: harness.EventCommand, Detail: detail})

	if c.judged, err = c.tree(ctx); err != nil && ctx.Err() == nil {
		c.log("hand-in: the checked tree: %v", err)
	}
	if why != "" || exit == 0 || ctx.Err() != nil {
		return ""
	}
	text, cut := checkFailure(first, last, size, out.Name(), fmt.Sprintf(
		"The repository's check failed (exit %d after %ds). Fix the cause and end again.", exit, seconds))
	keep = cut
	return text
}

// unchanged: the work tree is the one the last run left. One whose id
// cannot be read counts as changed.
func (c *repoCheck) unchanged(ctx context.Context) bool {
	if c.judged == "" {
		return false
	}
	tree, err := c.tree(ctx)
	if err != nil {
		c.log("hand-in: the work tree: %v", err)
	}
	return err == nil && tree == c.judged
}

// ends are the first and the last maxCheckBytes of f, and its size.
func ends(f *os.File) (first, last string, size int64) {
	if fi, err := f.Stat(); err == nil {
		size = fi.Size()
	}
	read := func(at int64) string {
		b := make([]byte, min(size, maxCheckBytes))
		n, _ := f.ReadAt(b, at)
		return string(b[:n])
	}
	return read(0), read(max(0, size-maxCheckBytes)), size
}

// checkFailure is the output of size bytes, of which first and last are the
// ends, with closing under it. One past the bounds keeps its first lines,
// where a failure starts, and its last, each in half the room, and names
// file, which holds it whole: cut is true.
func checkFailure(first, last string, size int64, file, closing string) (text string, cut bool) {
	whole := strings.ToValidUTF8(strings.TrimRight(last, "\n"), "")
	if size == int64(len(last)) && strings.Count(whole, "\n")+2 <= maxCheckLines && len(whole)+1+len(closing) <= maxCheckBytes {
		return strings.TrimPrefix(whole+"\n"+closing, "\n"), false
	}
	saved, marker := "Full output saved to: "+file, "...output truncated..."
	lines, bytes := (maxCheckLines-3)/2, (maxCheckBytes-len(saved)-len(marker)-len(closing)-4)/2
	return strings.Join([]string{saved, firstLines(first, lines, bytes), marker, lastLines(last, lines, bytes), closing}, "\n"), true
}

// firstLines are s's first lines within lines and bytes; a first line
// longer than bytes keeps its start.
func firstLines(s string, lines, bytes int) string {
	if len(s) > bytes {
		s = s[:bytes]
		if i := strings.LastIndexByte(s, '\n'); i >= 0 {
			s = s[:i]
		}
	}
	all := strings.Split(s, "\n")
	return strings.ToValidUTF8(strings.Join(all[:min(lines, len(all))], "\n"), "")
}

// lastLines are s's last lines within lines and bytes; a last line longer
// than bytes keeps its end.
func lastLines(s string, lines, bytes int) string {
	s = strings.TrimRight(s, "\n")
	if len(s) > bytes {
		s = s[len(s)-bytes:]
		if i := strings.IndexByte(s, '\n'); i >= 0 {
			s = s[i+1:]
		}
	}
	all := strings.Split(s, "\n")
	return strings.ToValidUTF8(strings.Join(all[max(0, len(all)-lines):], "\n"), "")
}
