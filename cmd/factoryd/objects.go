package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/procgroup"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/render"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/render/facts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

const (
	// objectsTime and objectsMemory bound one run of factoryd objects. The
	// activity GatePolicy, which waits for it, has two minutes, and
	// factoryd's container has the memory (k8s/factoryd.yaml).
	objectsTime   = 90 * time.Second
	objectsMemory = 384 << 20
	// exitStore is the exit code of a run that the store did not answer.
	exitStore = 3
)

// runObjects serves factoryd objects in a process of its own: it ends at its
// bounds, and it reaches nothing but the tree and the store.
func runObjects(args []string, stdin io.Reader, stdout, stderr io.Writer) (code int) {
	defer func() {
		if p := recover(); p != nil {
			fmt.Fprintf(stderr, "the build of the objects stopped: %v\n", p)
			code = 1
		}
	}()
	usage := func() int {
		fmt.Fprintln(stderr, "usage: factoryd objects check <dir> [--no-charts] | factoryd objects facts <before> <after>")
		return 2
	}
	charts := true
	rest := slices.DeleteFunc(slices.Clone(args), func(a string) bool {
		if a == "--no-charts" {
			charts = false
			return true
		}
		return false
	})
	if len(rest) < 2 {
		return usage()
	}
	if err := errors.Join(render.Confine(), syscall.Setrlimit(syscall.RLIMIT_DATA, &syscall.Rlimit{Cur: objectsMemory, Max: objectsMemory})); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	debug.SetMemoryLimit(objectsMemory * 3 / 4)
	time.AfterFunc(objectsTime, func() {
		fmt.Fprintf(stderr, "the build of the objects took longer than %s\n", objectsTime)
		os.Exit(1)
	})
	fail := func(err error) int {
		fmt.Fprintln(stderr, err)
		if errors.Is(err, render.ErrStore) {
			return exitStore
		}
		return 1
	}
	switch {
	case rest[0] == "check" && len(rest) == 2:
		files, err := policy.ReadDir(filepath.Join(rest[1], "factory"))
		if err != nil {
			return fail(err)
		}
		tree, err := policy.ParseTree(files)
		if err != nil {
			return fail(err)
		}
		lists := tree.Document.Risk.Objects
		if lists == nil {
			return fail(errors.New("factory/policy.yaml has no risk.objects"))
		}
		var store *render.Store
		if charts {
			store = render.NewStore(lists.Store, daemonURL("FORGEJO_URL"))
		}
		n, err := render.Check(tree.Document.Risk.For(lists.Repository), rest[1], store)
		if err != nil {
			return fail(err)
		}
		left := ""
		if !charts {
			left = ", without those of the charts"
		}
		fmt.Fprintf(stdout, "the files build %s%s\n", count(n, "object"), left)
		return 0
	case rest[0] == "facts" && len(rest) == 3 && charts:
		var risk policy.Risk
		if err := json.NewDecoder(stdin).Decode(&risk); err != nil {
			return fail(fmt.Errorf("the risk rules on the input: %w", err))
		}
		if risk.Objects == nil {
			return fail(errors.New("the risk rules on the input have no objects"))
		}
		found, err := render.Sort(risk, rest[1], rest[2], render.NewStore(risk.Objects.Store, daemonURL("FORGEJO_URL")))
		if err != nil {
			return fail(err)
		}
		if err := json.NewEncoder(stdout).Encode(found); err != nil {
			return fail(err)
		}
		return 0
	}
	return usage()
}

// objectsSlot lets one child build objects at a time: the bounds of two would
// pass the memory of factoryd's container.
var objectsSlot = make(chan struct{}, 1)

// objectFacts runs factoryd objects facts as a child that gets no secret of
// this process (RunnerConfig.ObjectFacts).
func objectFacts(ctx context.Context, risk policy.Risk, before, after string) ([]facts.Fact, error) {
	select {
	case objectsSlot <- struct{}{}:
		defer func() { <-objectsSlot }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	rules, err := json.Marshal(risk)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, self, "objects", "facts", before, after) // #nosec G204 -- this program, on two directories it made
	cmd.Env = []string{"FORGEJO_URL=" + daemonURL("FORGEJO_URL")}
	cmd.Stdin = bytes.NewReader(rules)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	procgroup.Own(cmd)
	cmd.Cancel = func() error { return procgroup.Kill(cmd) }
	cmd.WaitDelay = 5 * time.Second
	err = cmd.Run()
	says := strings.TrimSpace(errOut.String())
	var exit *exec.ExitError
	switch {
	case err == nil:
		var found []facts.Fact
		if err := json.Unmarshal(out.Bytes(), &found); err != nil {
			return nil, fmt.Errorf("factoryd objects facts: %w", err)
		}
		return found, nil
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case !errors.As(err, &exit) || exit.ExitCode() == exitStore:
		return nil, fmt.Errorf("factoryd objects facts: %w: %s", err, textutil.Truncate(says, 1000))
	case exit.ExitCode() != 1:
		// Go ends a process that gets no more memory with a code of its own
		line, _, _ := strings.Cut(says, "\n")
		return nil, facts.Refused(fmt.Sprintf("the build of the objects ended before its answer, most likely at its bound of %d MiB of memory (%s: %s)", objectsMemory>>20, err, textutil.Truncate(line, 200)))
	}
	return nil, facts.Refused(textutil.Truncate(says, 2000))
}
