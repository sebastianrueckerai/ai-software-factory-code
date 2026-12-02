package console

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// The chat's footers and -read name its file read where the sandbox's
// name read.
const (
	outlineFooter = `A body: file with from and to at a range's first and last line. Callers and callees: uses "path:line".`
	usesFooter    = "A body: file with from and to at a range's first and last line."
	codemapRead   = "file, from and to"
)

// codemapTimeout bounds one codemap child, codemapOut what factoryd keeps
// of its output: codemap's results stay under 6,000 bytes and a footer.
const (
	codemapTimeout = 30 * time.Second
	codemapOut     = 64 << 10
)

// codemapSlot lets one codemap child run at a time: one takes about
// 200 MB, and factoryd's container has 512Mi.
var codemapSlot = make(chan struct{}, 1)

// outlineText is the outline tool's answer: codemap's outline of the path
// at the ref, the whole tree when it names none.
func (t *turn) outlineText(in toolInput) (string, error) {
	if in.Ref == "" {
		return "", refuse(http.StatusBadRequest, "The outline read needs a ref.")
	}
	return t.codemap("outline", in.Ref, "-footer", outlineFooter, "outline",
		"-detail", in.Detail, "-from", strconv.Itoa(in.From), "--", cmp.Or(in.Path, "."))
}

// usesText is the uses tool's answer: codemap's callers and callees of
// the symbol at the ref.
func (t *turn) usesText(in toolInput) (string, error) {
	if in.Symbol == "" || in.Ref == "" {
		return "", refuse(http.StatusBadRequest, "The uses read needs a symbol and a ref.")
	}
	return t.codemap("uses", in.Ref, "-footer", usesFooter, "uses",
		"-depth", strconv.Itoa(in.Depth), "-from", strconv.Itoa(in.From), "--", in.Symbol)
}

// codemap runs the codemap command with args on the tarball of the
// project's repository at ref: its result, or its refusal as the result.
// Any other end fails with the first line of its error output.
func (t *turn) codemap(tool, ref string, args ...string) (string, error) {
	raw, err := t.archive(tool, ref)
	if err != nil {
		return "", err
	}
	select {
	case codemapSlot <- struct{}{}:
		defer func() { <-codemapSlot }()
	case <-t.r.Context().Done():
		return "", t.r.Context().Err()
	}
	ctx, cancel := context.WithTimeout(t.r.Context(), codemapTimeout)
	defer cancel()
	stdout, stderr := &capped{n: codemapOut}, &capped{n: 4 << 10}
	cmd := exec.CommandContext(ctx, "codemap", append([]string{"-tar", "-read", codemapRead}, args...)...) // #nosec G204 -- no shell, a fixed binary; the path or symbol follows "--", so it is no flag
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(raw), stdout, stderr
	cmd.Env = []string{"GOMAXPROCS=2"}
	err = cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil || errors.As(err, &exit) && exit.ExitCode() == 1:
		return stdout.String(), nil
	case errors.Is(err, exec.ErrNotFound):
		return "", fmt.Errorf("codemap is not on factoryd's PATH: %w", err)
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "", fmt.Errorf("codemap ran over its %s", codemapTimeout)
	}
	if line, _, _ := strings.Cut(stderr.String(), "\n"); line != "" {
		return "", errors.New(line)
	}
	return "", fmt.Errorf("codemap: %w", err)
}

// capped keeps the first n bytes written to it.
type capped struct {
	bytes.Buffer
	n int
}

func (w *capped) Write(p []byte) (int, error) {
	w.Buffer.Write(p[:min(len(p), max(w.n-w.Len(), 0))])
	return len(p), nil
}
