// Command codemap prints the outline of Go, TypeScript, JavaScript and
// Python code and the callers and callees of one declaration
// (internal/codemap). It reads the tree in its directory, or with -tar the
// gzip tarball on its input, whose paths lose their first element. -read
// names the read call's arguments where a text points to it, offset and
// limit by default. "numbers ROOT" prints the measures of the tree at ROOT
// as one JSON list.
//
// Exit 0 prints the result and the footer, exit 1 a refusal that names the
// state and the fitting action, exit 2 a usage or read error on the error
// output.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codemap"
)

const usage = `usage:
  codemap [-tar] [-footer TEXT] [-read ARGS] outline [-detail names|signatures|docs|code] [-from N] PATH
  codemap [-tar] [-footer TEXT] [-read ARGS] uses [-depth N] [-from N] SYMBOL
  codemap numbers [-long N] ROOT
`

// runLimit bounds a run from its start: past it, the index refuses, so a
// caller's own timeout sees a refusal and not a kill.
var runLimit = 20 * time.Second

var footers = map[string]string{
	"outline": `A body: read the file with offset at a range's first line. Callers and callees: uses "path:line".`,
	"uses":    "A body: read the file with offset at a range's first line.",
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, "."))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer, dir string) int {
	ctx, cancel := context.WithTimeoutCause(context.Background(), runLimit, fmt.Errorf("indexing the tree took over %s", runLimit))
	defer cancel()
	bad := func(err error) int {
		fmt.Fprintf(stderr, "codemap: %v\n%s", err, usage)
		return 2
	}
	top := flag.NewFlagSet("codemap", flag.ContinueOnError)
	top.SetOutput(io.Discard)
	tarIn := top.Bool("tar", false, "")
	footer := top.String("footer", "", "")
	read := top.String("read", "", "")
	if err := top.Parse(args); err != nil {
		return bad(err)
	}
	if top.NArg() == 0 {
		return bad(errors.New("no command"))
	}
	name := top.Arg(0)
	sub := flag.NewFlagSet(name, flag.ContinueOnError)
	sub.SetOutput(io.Discard)
	from, detail, depth, long := 0, "", 1, 80
	switch name {
	case "outline":
		sub.StringVar(&detail, "detail", "", "")
		sub.IntVar(&from, "from", 0, "")
	case "uses":
		sub.IntVar(&depth, "depth", 1, "")
		sub.IntVar(&from, "from", 0, "")
	case "numbers":
		sub.IntVar(&long, "long", 80, "")
	default:
		return bad(fmt.Errorf("no command %q", name))
	}
	if err := sub.Parse(top.Args()[1:]); err != nil {
		return bad(err)
	}
	if sub.NArg() != 1 {
		return bad(fmt.Errorf("%s takes one argument, got %d", name, sub.NArg()))
	}

	if name == "numbers" {
		dir = sub.Arg(0)
	}
	files, readErr := codemap.Dir(ctx, dir), func() error { return nil }
	if *tarIn {
		files, readErr = codemap.Tar(ctx, stdin)
	}
	x := codemap.Build(ctx, files)
	if *read != "" {
		x.Read = *read
	}
	if err := readErr(); err != nil {
		fmt.Fprintf(stderr, "codemap: the tarball does not read: %v\n", err)
		return 2
	}
	var out string
	var err error
	switch name {
	case "outline":
		out, err = x.Outline(sub.Arg(0), codemap.Detail(detail), from)
	case "uses":
		out, err = x.Uses(sub.Arg(0), depth, from)
	case "numbers":
		var ns []codemap.Number
		if ns, err = x.Numbers(long); err == nil {
			err = json.NewEncoder(stdout).Encode(ns)
			if err == nil {
				return 0
			}
		}
	}
	if r := (*codemap.Refusal)(nil); errors.As(err, &r) {
		fmt.Fprintln(stdout, r.Text)
		return 1
	}
	if err != nil {
		fmt.Fprintf(stderr, "codemap: %v\n", err)
		return 2
	}
	if *footer == "" {
		*footer = footers[name]
	}
	// code ends with its own line on how to read the lines it shows
	if codemap.Detail(detail) != codemap.Code {
		out += "\n" + *footer
	}
	fmt.Fprintln(stdout, out)
	return 0
}
