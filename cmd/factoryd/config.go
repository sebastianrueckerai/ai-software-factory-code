package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/render/child"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

// run serves the offline subcommands and returns the exit code: 0 done, 1
// refused, 2 usage.
//
//	factoryd schema --out <dir> --commit <sha>
//	                               writes one JSON Schema per file kind and
//	                               the commit of the code they come from
//	factoryd config check <dir>    judges a tree as the loader does
//	                               (CheckTree, the ladder from MODEL and
//	                               STRONGER_MODEL) and warns about a
//	                               schema/ copy unlike the generated
//	factoryd config explain [--tree <dir>] <process> <card kind>
//	                               prints the path of a card kind through a
//	                               process of a valid tree (default factory)
//	factoryd follow check <dir> [--base <dir>]
//	                               the infra repository's check before a
//	                               merge (internal/follow)
//	factoryd follow [-w] <dir>     prints what the infra tree has behind
//	                               the lists, and with -w writes it
//	factoryd objects check <dir> [--no-charts]
//	                               builds the cluster's objects from the
//	                               infra tree and holds them to the lists
//	                               of its policy file (internal/render)
//	factoryd objects facts <before> <after>
//	                               prints what a change between two infra
//	                               trees does to the objects, as JSON, by
//	                               the risk rules on its input
//	factoryd manual --out <file>   rewrites the marked spend-rail section
//	                               of the markdown file with the table
//	                               generated from the policy schema and the
//	                               catalogue in internal/policy/manual.go
func run(args []string, stdout, stderr io.Writer) int {
	switch {
	case len(args) >= 1 && args[0] == "schema":
		fs := flag.NewFlagSet("schema", flag.ContinueOnError)
		fs.SetOutput(stderr)
		out := fs.String("out", "", "directory the schema files are written to")
		commit := fs.String("commit", "", "the full sha of the code commit the schemas come from")
		if err := fs.Parse(args[1:]); err != nil || *out == "" || !fullSHA.MatchString(*commit) || fs.NArg() != 0 {
			fmt.Fprintln(stderr, "usage: factoryd schema --out <dir> --commit <sha>")
			return 2
		}
		if err := writeSchemas(*out, *commit); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		fmt.Fprintf(stdout, "schemas written to %s\n", *out)
		return 0
	case len(args) >= 1 && args[0] == "follow":
		return runFollow(args[1:], stdout, stderr)
	case len(args) >= 1 && args[0] == "objects":
		return child.Run(args[1:], daemonURL("FORGEJO_URL"), child.Time, os.Stdin, stdout, stderr)
	case len(args) >= 1 && args[0] == "manual":
		fs := flag.NewFlagSet("manual", flag.ContinueOnError)
		fs.SetOutput(stderr)
		out := fs.String("out", "", "the markdown file whose marked spend-rail section is rewritten")
		if err := fs.Parse(args[1:]); err != nil || *out == "" || fs.NArg() != 0 {
			fmt.Fprintln(stderr, "usage: factoryd manual --out <file>")
			return 2
		}
		if err := rewriteManual(*out); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		fmt.Fprintf(stdout, "spend-rail table written to %s\n", *out)
		return 0
	case len(args) == 3 && args[0] == "config" && args[1] == "check":
		tree, diffs, err := checkTree(args[2])
		if err != nil {
			fmt.Fprintf(stderr, "%s: rejected:\n%v\n", args[2], err)
			return 1
		}
		for _, d := range diffs {
			fmt.Fprintf(stdout, "warning: %s differs from this factoryd's schema (factoryd opens a pull request for it)\n", filepath.Join(args[2], d.Path))
		}
		fmt.Fprintf(stdout, "%s: ok, %s, %s, %s\n", args[2], count(len(tree.Projects), "project"), count(len(tree.Processes), "process"), count(len(tree.Templates), "template"))
		fmt.Fprintln(stdout, "open cards per track: checked by the running factoryd only")
		return 0
	case len(args) >= 2 && args[0] == "config" && args[1] == "explain":
		fs := flag.NewFlagSet("explain", flag.ContinueOnError)
		fs.SetOutput(stderr)
		dir := fs.String("tree", "factory", "the configuration tree")
		if err := fs.Parse(args[2:]); err != nil || fs.NArg() != 2 {
			fmt.Fprintln(stderr, "usage: factoryd config explain [--tree <dir>] <process> <card kind>")
			return 2
		}
		text, err := explain(*dir, fs.Arg(0), fs.Arg(1))
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		fmt.Fprint(stdout, text)
		return 0
	}
	fmt.Fprintln(stderr, "usage: factoryd config check <dir> | factoryd config explain [--tree <dir>] <process> <card kind> | factoryd schema --out <dir> --commit <sha> | factoryd manual --out <file> | factoryd follow check <dir> [--base <dir>] | factoryd follow [-w] <dir> | factoryd objects check <dir> [--no-charts] | factoryd objects facts <before> <after>")
	return 2
}

// count is n things, in the plural unless one.
func count(n int, thing string) string {
	if n == 1 {
		return "1 " + thing
	}
	if strings.HasSuffix(thing, "s") {
		return fmt.Sprintf("%d %ses", n, thing)
	}
	return fmt.Sprintf("%d %ss", n, thing)
}

// explain is the text of a card kind's path through process in the tree
// dir, which must pass the loader's check.
func explain(dir, process, kind string) (string, error) {
	files, err := policy.ReadDir(dir)
	if err != nil {
		return "", err
	}
	tree, err := factoryd.CheckTree(files, ladder().Aliases())
	if err != nil {
		return "", fmt.Errorf("%s: rejected:\n%w", dir, err)
	}
	p, ok := tree.Processes[process]
	if !ok {
		return "", fmt.Errorf("no process %s: no file %s (processes: %s)", process, policy.ProcessFile(process), strings.Join(slices.Sorted(maps.Keys(tree.Processes)), ", "))
	}
	return policy.BuildGraph(process, p, tree.Document).Explain(kind)
}

// fullSHA is a commit's full sha.
var fullSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

func writeSchemas(dir, commit string) error {
	schemas, err := policy.Schemas()
	if err != nil {
		return err
	}
	schemas[policy.SchemaCommit] = []byte(commit + "\n")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	for name, b := range schemas {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil { // #nosec G306 -- committed, world-readable schema files
			return err
		}
	}
	return nil
}

// rewriteManual reads the markdown file at path, replaces its marked
// spend-rail section with the generated table and writes it back in
// place.
func rewriteManual(path string) error {
	doc, err := os.ReadFile(path) // #nosec G304 -- the human's own path argument
	if err != nil {
		return err
	}
	out, err := policy.RewriteSpendRails(doc)
	if err != nil {
		return err
	}
	return os.WriteFile(path, out, 0o644) // #nosec G306 G703 -- the human's own manual page, in place
}

// checkTree judges dir as the loader does and names its stale or missing
// schema copies.
func checkTree(dir string) (policy.Tree, []policy.SchemaDifference, error) {
	files, err := policy.ReadDir(dir)
	if err != nil {
		return policy.Tree{}, nil, err
	}
	tree, err := factoryd.CheckTree(files, ladder().Aliases())
	diffs, diffErr := policy.DiffSchemas(files)
	return tree, diffs, errors.Join(err, policy.CheckSchemas(files), diffErr)
}

// ladder is factoryd's model ladder, which the loader and the check hold a
// tree against.
func ladder() activityio.ModelLadder {
	return activityio.ModelLadder{
		Start:    env("MODEL", "factory/"+policy.Small),
		Stronger: env("STRONGER_MODEL", "factory/"+policy.Big),
	}
}
