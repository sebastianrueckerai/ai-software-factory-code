// Package child builds the cluster's objects in a process of its own, which has
// bounds on time and memory, gets no secret, and reaches nothing but the files
// and the store: factoryd objects.
package child

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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

// Time and memory bound one run. The activity GatePolicy, which waits for it,
// has two minutes, and factoryd's container has the memory (k8s/factoryd.yaml).
const (
	Time   = 90 * time.Second
	memory = 384 << 20
	// exitStore is the exit code of a run that the store did not answer.
	exitStore = 3
)

// Run serves factoryd objects, with args as the arguments behind that name. It
// ends this process when it takes longer than limit. store is the address of the
// store. Only a process that does nothing else may call it (render.Confine).
func Run(args []string, store string, limit time.Duration, stdin io.Reader, stdout, stderr io.Writer) (code int) {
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
	// Go takes memory for each processor at the start: on 32 of them the infra
	// repository's build came to 381 MiB, and on 2, the container's, to 256
	if os.Getenv("GOMAXPROCS") != "2" {
		self, err := os.Executable()
		if err = errors.Join(err, os.Setenv("GOMAXPROCS", "2")); err == nil {
			err = syscall.Exec(self, os.Args, os.Environ()) // #nosec G204 G702 -- this program again, with the same arguments
		}
		fmt.Fprintln(stderr, err)
		return 1
	}
	if err := errors.Join(render.Confine(), syscall.Setrlimit(syscall.RLIMIT_DATA, &syscall.Rlimit{Cur: memory, Max: memory})); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	debug.SetMemoryLimit(memory * 3 / 4)
	// stderr is the refusal's text, so the libraries' warnings go nowhere
	log.SetOutput(io.Discard)
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	os.Stderr = null
	time.AfterFunc(limit, func() {
		fmt.Fprintf(stderr, "the build of the objects took longer than %s: make the change smaller, or call `escalate` with this text\n", limit)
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
		var from *render.Store
		if charts {
			from = render.NewStore(lists.Store, store)
		}
		n, err := render.Check(tree.Document.Risk.For(lists.Repository), rest[1], from)
		if err != nil {
			return fail(err)
		}
		left := ""
		if !charts {
			left = ", without those of the charts"
		}
		fmt.Fprintf(stdout, "the files build %s%s\n", textutil.Plural(n, "object", "objects"), left)
		return 0
	case rest[0] == "facts" && len(rest) == 3 && charts:
		var risk policy.Risk
		if err := json.NewDecoder(stdin).Decode(&risk); err != nil {
			return fail(fmt.Errorf("the risk rules on the input: %w", err))
		}
		if risk.Objects == nil {
			return fail(errors.New("the risk rules on the input have no objects"))
		}
		found, err := render.Sort(risk, rest[1], rest[2], render.NewStore(risk.Objects.Store, store))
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

// noMemory matches the last words of Go's runtime when it gets no more memory.
// The runtime may also use the memory that it did not get, which ends in SIGSEGV.
var noMemory = regexp.MustCompile(`^(fatal error|runtime): .*memory|^fatal error: unexpected signal|^SIGSEGV`)

// slot lets one child build objects at a time: the bounds of two would
// pass the memory of factoryd's container.
var slot = make(chan struct{}, 1)

// Facts gives a function that runs factoryd objects facts as a child, which gets
// no secret of this process (RunnerConfig.ObjectFacts). store is the address of
// the store.
func Facts(store string) func(ctx context.Context, risk policy.Risk, before, after string) ([]facts.Fact, error) {
	return func(ctx context.Context, risk policy.Risk, before, after string) ([]facts.Fact, error) {
		select {
		case slot <- struct{}{}:
			defer func() { <-slot }()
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
		cmd.Env = []string{"FORGEJO_URL=" + store}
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
			line, _, _ := strings.Cut(says, "\n")
			if noMemory.MatchString(line) {
				return nil, facts.Refused(fmt.Sprintf("the build of the objects reached its bound of %d MiB of memory (%s): make the change smaller if it adds many or large objects, else call `escalate` with this text", memory>>20, textutil.Truncate(line, 200)))
			}
			return nil, facts.Refused(fmt.Sprintf("the build of the objects ended without an answer (%s: %s): call `escalate` with this text", err, textutil.Truncate(line, 200)))
		}
		return nil, facts.Refused(textutil.Truncate(says, 2000))
	}
}
