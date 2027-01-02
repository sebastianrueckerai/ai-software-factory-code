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
	"runtime"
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
	// inChild is the argument of the process that builds, which start alone gives.
	inChild = "child"
	// exitStore is the exit code of a run that the store did not answer.
	exitStore = 3
)

// Run serves factoryd objects, with args as the arguments behind that name. The
// build runs in a child, whose process ends when it takes longer than limit.
// store is the address of the store. Only a process that does nothing else may
// call it (render.Confine).
func Run(args []string, store string, limit time.Duration, stdin io.Reader, stdout, stderr io.Writer) (code int) {
	defer func() {
		if p := recover(); p != nil {
			fmt.Fprintf(stderr, "the build of the objects stopped: %v\n", p)
			code = 1
		}
	}()
	builds := len(args) > 0 && args[0] == inChild
	if builds {
		args = args[1:]
	}
	charts := true
	rest := slices.DeleteFunc(slices.Clone(args), func(a string) bool {
		if a == "--no-charts" {
			charts = false
			return true
		}
		return false
	})
	check := len(rest) == 2 && rest[0] == "check"
	if !check && (len(rest) != 3 || rest[0] != "facts" || !charts) {
		fmt.Fprintln(stderr, "usage: factoryd objects check <dir> [--no-charts] | factoryd objects facts <before> <after>")
		return 2
	}
	if !builds {
		out, says, code, err := start(context.Background(), os.Environ(), stdin, args...)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		fmt.Fprint(stdout, out)
		fmt.Fprint(stderr, says)
		return code
	}
	if err := render.Confine(); err != nil {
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
	if check {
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
	}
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

// start runs factoryd objects with args as a child with the environment env. It
// gives the output and the exit code of a child that answered, which is 0, 1 or
// exitStore.
func start(ctx context.Context, env []string, stdin io.Reader, args ...string) (out, says string, code int, err error) {
	self, err := os.Executable()
	if err != nil {
		return "", "", 0, err
	}
	cmd := exec.CommandContext(ctx, self, append([]string{"objects", inChild}, args...)...) // #nosec G204 -- this program again
	// Go takes memory for each processor at the start: on 32 of them the infra
	// repository's build came to 381 MiB, and on 2, the container's, to 256
	cmd.Env = append(env, "GOMAXPROCS=2")
	cmd.Stdin = stdin
	var outText, errText strings.Builder
	cmd.Stdout, cmd.Stderr = &outText, &errText
	procgroup.Own(cmd)
	// No child outlives its watch. The kernel ties the signal to this thread.
	cmd.SysProcAttr.Pdeathsig = syscall.SIGKILL
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	cmd.Cancel = func() error { return procgroup.Kill(cmd) }
	cmd.WaitDelay = 5 * time.Second
	full := false
	if err = cmd.Start(); err == nil {
		full, err = watch(cmd)
	}
	out, says = outText.String(), errText.String()
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return "", "", 0, ctx.Err()
	case full:
		return "", "", 0, facts.Refused(fmt.Sprintf("the build of the objects reached its bound of %d MiB of memory: make the change smaller if it adds many or large objects, else call `escalate` with this text", memory>>20))
	case err == nil:
		return out, says, 0, nil
	case !errors.As(err, &exit):
		return "", "", 0, fmt.Errorf("factoryd objects %s: %w: %s", args[0], err, textutil.Truncate(strings.TrimSpace(says), 1000))
	case exit.ExitCode() == 1 || exit.ExitCode() == exitStore:
		return out, says, exit.ExitCode(), nil
	}
	line, _, _ := strings.Cut(strings.TrimSpace(says), "\n")
	return "", "", 0, facts.Refused(fmt.Sprintf("the build of the objects ended without an answer (%s: %s): call `escalate` with this text", err, textutil.Truncate(line, 200)))
}

// watch waits for the end of cmd. It kills cmd when its resident memory passes
// the bound, which full tells, or when it cannot read that memory. gVisor does
// not hold a Go process to RLIMIT_DATA, so no limit of the kernel does this.
func watch(cmd *exec.Cmd) (full bool, err error) {
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	for {
		select {
		case err := <-ended:
			return false, err
		case <-time.After(10 * time.Millisecond):
		}
		var size, resident int
		statm, unread := os.ReadFile(fmt.Sprintf("/proc/%d/statm", cmd.Process.Pid))
		if unread == nil {
			_, unread = fmt.Sscan(string(statm), &size, &resident)
		}
		if full = resident*os.Getpagesize() > memory; !full && unread == nil {
			continue
		}
		_ = procgroup.Kill(cmd)
		// a child that ended by itself has no memory to read, and its end counts
		if err = <-ended; err != nil && unread != nil {
			err = fmt.Errorf("%w: %w", err, unread)
		}
		return full, err
	}
}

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
		rules, err := json.Marshal(risk)
		if err != nil {
			return nil, err
		}
		out, says, code, err := start(ctx, []string{"FORGEJO_URL=" + store}, bytes.NewReader(rules), "facts", before, after)
		says = strings.TrimSpace(says)
		switch {
		case err != nil:
			return nil, err
		case code == exitStore:
			return nil, fmt.Errorf("factoryd objects facts: exit status %d: %s", code, textutil.Truncate(says, 1000))
		case code != 0:
			return nil, facts.Refused(textutil.Truncate(says, 2000))
		}
		var found []facts.Fact
		if err := json.Unmarshal([]byte(out), &found); err != nil {
			return nil, fmt.Errorf("factoryd objects facts: %w", err)
		}
		return found, nil
	}
}
