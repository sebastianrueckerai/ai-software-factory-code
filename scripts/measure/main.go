// Command measure prints the numbers of the working tree as one JSON list:
// codemap's, then scc's, dupl's and a count of suppression markers. It runs
// from the repository root and is the work of `bash check measure`.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

func main() {
	es, err := measure()
	if err != nil {
		fmt.Fprintln(os.Stderr, "measure:", err)
		os.Exit(1)
	}
	es, dropped, err := finish(es)
	if err != nil {
		fmt.Fprintln(os.Stderr, "measure:", err)
		os.Exit(1)
	}
	if dropped > 0 {
		fmt.Fprintf(os.Stderr, "measure: dropped the %d lowest per-file complexity entries to stay within %d entries\n", dropped, maxEntries)
	}
	out, err := json.Marshal(es)
	if err != nil {
		fmt.Fprintln(os.Stderr, "measure:", err)
		os.Exit(1)
	}
	fmt.Printf("%s\n", out)
}

func measure() ([]Entry, error) {
	tracked, err := run("git", "", "git", "ls-files", "-z")
	if err != nil {
		return nil, err
	}
	var files, goFiles []string
	for _, p := range strings.Split(string(tracked), "\x00") {
		if _, err := os.Stat(p); p != "" && err == nil && measured(p) {
			files = append(files, p)
			if strings.HasSuffix(p, ".go") {
				goFiles = append(goFiles, p)
			}
		}
	}
	var es []Entry

	codemap := []string{"codemap", "numbers", "."}
	if _, err := exec.LookPath("codemap"); err != nil {
		codemap = []string{"go", "run", "./cmd/codemap", "numbers", "."}
	}
	raw, err := run("codemap", "", codemap[0], codemap[1:]...)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var numbers []Entry
	if err := dec.Decode(&numbers); err != nil {
		return nil, fmt.Errorf("codemap output is not a list of entries: %w", err)
	}
	es = append(es, numbers...)

	versions, err := os.ReadFile("tool-versions")
	if err != nil {
		return nil, err
	}
	version := func(name string) (string, error) {
		for _, l := range strings.Split(string(versions), "\n") {
			if v, ok := strings.CutPrefix(l, name+"="); ok {
				return v, nil
			}
		}
		return "", fmt.Errorf("tool-versions has no %s", name)
	}

	if len(files) > 0 {
		v, err := version("SCC")
		if err != nil {
			return nil, err
		}
		raw, err := run("scc", "", "go", append([]string{"run", "github.com/boyter/scc/v3@" + v, "--format", "json", "--by-file", "--no-cocomo"}, files...)...)
		if err != nil {
			return nil, err
		}
		scc, err := sccEntries(raw)
		if err != nil {
			return nil, err
		}
		es = append(es, scc...)
	}

	root, err := os.OpenRoot(".")
	if err != nil {
		return nil, err
	}
	defer root.Close()
	lines, suppressed := map[string]int{}, map[string]int{}
	for _, p := range files {
		isGo := strings.HasSuffix(p, ".go")
		if !isGo && !source.MatchString(p) {
			continue
		}
		src, err := root.ReadFile(p)
		if err != nil {
			return nil, err
		}
		suppressed[p] = suppressionCount(string(src))
		if isGo {
			lines[p] = strings.Count(string(src), "\n")
			if len(src) > 0 && src[len(src)-1] != '\n' {
				lines[p]++
			}
		}
	}
	es = append(es, suppressionEntries(suppressed)...)

	if len(goFiles) > 0 {
		v, err := version("DUPL")
		if err != nil {
			return nil, err
		}
		raw, err := run("dupl", strings.Join(goFiles, "\n")+"\n", "go", "run", "github.com/mibk/dupl@"+v, "-files", "-plumbing", "-t", "100")
		if err != nil {
			return nil, err
		}
		dup, err := duplicationEntries(string(raw), lines)
		if err != nil {
			return nil, err
		}
		es = append(es, dup...)
	}
	return es, nil
}

// run returns the standard output of a program; its standard error goes to ours.
func run(label, stdin, name string, args ...string) ([]byte, error) {
	cmd := exec.Command(name, args...) // #nosec G204 -- the callers name the programs; only the file names vary
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s failed: %w", label, err)
	}
	return out, nil
}
