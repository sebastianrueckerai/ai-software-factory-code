package main

// agentdoc regenerates the factory's agent context map: it captures each
// documented agent's first model request — the direct clients through the
// real code against an in-process fake gateway, the opencode loop modes
// through the pinned binary on a scripted model and the gateway's real
// MCP tool list — labels every part by the builder that made it, and
// writes one page per agent plus the literal wire bodies. It is offline
// and deterministic; no LLM runs. Unlabelled bytes, a span that no longer
// matches, a symbol that resolves nowhere — each is rot, is printed, and
// makes the tool exit non-zero without shipping. With -check it writes
// nothing where it points: it regenerates into a scratch directory and
// names the files a regeneration would move, the pins masked; with -result
// it ends with what such a regeneration writes, between two marker lines,
// as the agentdoc pod hands it to factoryd, which commits it.
//
//	go run ./cmd/agentdoc -out <design repo>/docs/agents -flow <design repo>/docs/card-flow.md -policy <infra repo>/factory -opencode <pinned opencode> [-check [-result]]

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/console"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func main() {
	os.Exit(run())
}

func run() int {
	out := flag.String("out", "", "the docs/agents directory the pages regenerate into")
	policyDir := flag.String("policy", "", "the factory configuration tree directory (the loader's input)")
	opencode := flag.String("opencode", os.Getenv("OPENCODE_RECORD_BIN"), "the pinned opencode binary the loop modes' captures drive")
	flowFile := flag.String("flow", "", "the card flow file the generated block splices into (optional; one family with the map)")
	check := flag.Bool("check", false, "write nothing: regenerate into a scratch directory and name the files of -out and -flow a regeneration moves, the pins masked; exit 0 when current")
	result := flag.Bool("result", false, "with -check, end with what a regeneration writes that differs from -out and -flow, pins too, and the map's files it drops, between two marker lines, as the agentdoc pod hands them to factoryd: nothing when current; exit 0 when stale too")
	flag.Parse()
	if *out == "" || *policyDir == "" || *result && !*check {
		fmt.Fprintln(os.Stderr, "usage: agentdoc -out <docs/agents> -policy <factory tree> [-flow <card flow file>] [-opencode <pinned binary>] [-check [-result]]")
		return 2
	}
	anyLoop := false
	for _, a := range registry {
		anyLoop = anyLoop || a.Loop
	}
	if anyLoop {
		if *opencode == "" {
			fmt.Fprintln(os.Stderr, "agentdoc: the loop modes drive the pinned opencode binary; pass -opencode <path> or set OPENCODE_RECORD_BIN")
			return 2
		}
		if err := checkOpencodeVersion(*opencode, factoryd.AgentDocOpencodeVersion); err != nil {
			fmt.Fprintf(os.Stderr, "agentdoc: %v\n", err)
			return 1
		}
	}
	v, err := loadPolicy(*policyDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "agentdoc: %v\n", err)
		return 1
	}
	root, err := moduleRoot()
	if err != nil {
		fmt.Fprintf(os.Stderr, "agentdoc: %v\n", err)
		return 1
	}
	sha, err := gitSHA(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "agentdoc: %v\n", err)
		return 1
	}
	if err := requireCleanTree(root); err != nil {
		fmt.Fprintf(os.Stderr, "agentdoc: %v\n", err)
		return 1
	}
	syms, err := loadSymbols(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "agentdoc: %v\n", err)
		return 1
	}
	bake, err := os.MkdirTemp("", "agentdoc-bake-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "agentdoc: %v\n", err)
		return 1
	}
	defer os.RemoveAll(bake)
	if err := factoryd.AgentDocBake(root, bake); err != nil {
		fmt.Fprintf(os.Stderr, "agentdoc: the opencode bake: %v\n", err)
		return 1
	}
	ctx := context.Background()
	var failed bool
	var rows []indexRow
	cards := map[string]factoryd.ContextFixture{}
	var pages []pageFile
	var wholes []wholePage
	for _, a := range registry {
		var md string
		var raw []byte
		var pageLabelRaw []byte
		var failures []string
		var row indexRow
		switch {
		case a.Loop:
			spans, rec, err := factoryd.AgentDocLoop(ctx, a.ID, *opencode, bake, v)
			if err != nil {
				fmt.Fprintf(os.Stderr, "agentdoc: %s: capture: %v\n", a.ID, err)
				failed = true
				continue
			}
			md, failures = page(a, sha, v.Commit, syms, rec, spans)
			raw = rec.Raw
			row, err = rowOf(a, rec, spans)
			if err != nil {
				fmt.Fprintf(os.Stderr, "agentdoc: %s: %v\n", a.ID, err)
				failed = true
				continue
			}
		default:
			g := agentdoc.NewGateway(a.Answer(a.ID))
			spans, err := a.Capture(ctx, a.ID, g.URL, v, nil)
			recs := g.Bodies()
			g.Close()
			switch {
			case err != nil:
				fmt.Fprintf(os.Stderr, "agentdoc: %s: capture: %v\n", a.ID, err)
				failed = true
				continue
			}
			labelRaw, chat, err := directCaptureBodies(a, recs)
			if err != nil {
				fmt.Fprintf(os.Stderr, "agentdoc: %s: %v\n", a.ID, err)
				failed = true
				continue
			}
			md, failures = page(a, sha, v.Commit, syms, chat, spans)
			raw = chat.Raw
			pageLabelRaw = labelRaw
			row, err = rowOf(a, chat, spans)
			if err != nil {
				fmt.Fprintf(os.Stderr, "agentdoc: %s: %v\n", a.ID, err)
				failed = true
				continue
			}
		}
		if len(failures) > 0 {
			for _, f := range failures {
				fmt.Fprintf(os.Stderr, "agentdoc: %s\n", f)
			}
			failed = true
			continue
		}
		pages = append(pages, pageFile{a.ID, md, raw, pageLabelRaw})
		rows = append(rows, row)
	}
	for _, a := range registry {
		for _, m := range a.Moments {
			card, ok := cards[m.Card]
			if !ok {
				path := filepath.Join(root, "cmd", "agentdoc", "testdata", "cards", m.Card+".json")
				card, err = factoryd.LoadContextFixture(path)
				if err != nil {
					fmt.Fprintf(os.Stderr, "agentdoc: %s/%s: load card %s: %v\n", a.ID, m.File, m.Card, err)
					failed = true
					continue
				}
				cards[m.Card] = card
			}
			var spans []agentdoc.Span
			var rec agentdoc.Recorded
			switch {
			case a.Loop:
				spans, rec, err = factoryd.AgentDocLoopMoment(ctx, a.ID, m.File, m.Push, *opencode, bake, v, card)
			case a.Pkg == "internal/console":
				spans, rec, err = console.AgentDocConsoleMoment(ctx, a.ID, m.File, v, nil, card)
			default:
				spans, rec, err = factoryd.AgentDocDirectMoment(ctx, a.ID, m.File, v, nil, card)
			}
			if err != nil {
				fmt.Fprintf(os.Stderr, "agentdoc: %s/%s: capture: %v\n", a.ID, m.File, err)
				failed = true
				continue
			}
			md, failures := wholeFile(a, m, card, sha, v.Commit, factoryd.AgentDocOpencodeVersion, rec, spans)
			if len(failures) > 0 {
				for _, f := range failures {
					fmt.Fprintf(os.Stderr, "agentdoc: %s\n", f)
				}
				failed = true
				continue
			}
			wholes = append(wholes, wholePage{a.ID, m.File, md, rec.Raw})
		}
	}
	if failed {
		fmt.Fprintln(os.Stderr, "agentdoc: the map rotted; nothing shipped")
		return 1
	}
	imd, ifailures := index(rows, sha, v.Commit, factoryd.AgentDocOpencodeVersion)
	if len(ifailures) > 0 {
		for _, f := range ifailures {
			fmt.Fprintf(os.Stderr, "agentdoc: %s\n", f)
		}
		fmt.Fprintln(os.Stderr, "agentdoc: the map rotted; nothing shipped")
		return 1
	}
	// nothing lands on disk until every page and the index rendered clean,
	// so "nothing shipped" stays true
	outDir, flowPath := *out, *flowFile
	if *check {
		scratch, err := os.MkdirTemp("", "agentdoc-check-")
		if err != nil {
			fmt.Fprintf(os.Stderr, "agentdoc: %v\n", err)
			return 1
		}
		defer os.RemoveAll(scratch)
		if outDir, flowPath, err = mirror(scratch, *out, *flowFile); err != nil {
			fmt.Fprintf(os.Stderr, "agentdoc: %v\n", err)
			return 1
		}
	}
	if err := ship(outDir, pages, wholes, imd); err != nil {
		fmt.Fprintf(os.Stderr, "agentdoc: %v\n", err)
		return 1
	}
	if flowPath != "" {
		if err := writeFlow(flowPath, v); err != nil {
			fmt.Fprintf(os.Stderr, "agentdoc: flow: %v\n", err)
			return 1
		}
	}
	if *check {
		moved, err := stale(*out, outDir, *flowFile, flowPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "agentdoc: %v\n", err)
			return 1
		}
		var res agentdoc.Result
		if len(moved) == 0 {
			fmt.Println("agentdoc: current")
		} else {
			fmt.Println("agentdoc: stale; a regeneration moves:")
			for _, m := range moved {
				fmt.Println("  " + m)
			}
			if *result {
				if res, err = regenerated(*out, outDir, *flowFile, flowPath); err != nil {
					fmt.Fprintf(os.Stderr, "agentdoc: %v\n", err)
					return 1
				}
			}
		}
		if !*result {
			if len(moved) > 0 {
				return 1
			}
			return 0
		}
		enc, err := res.Encode()
		if err != nil {
			fmt.Fprintf(os.Stderr, "agentdoc: %v\n", err)
			return 1
		}
		fmt.Print(enc)
		return 0
	}
	fmt.Printf("agentdoc: %d pages, %d whole-request files and the index into %s\n", len(pages), len(wholes), *out)
	return 0
}

// wholePage is one rendered whole-request file and its raw wire body.
type wholePage struct {
	id, file, md string
	raw          []byte
}

// ship lands the pages, the whole-request files and the index under out,
// then sweeps the map's files the run did not write. A page that links a
// file the run does not write refuses the ship before anything lands.
func ship(out string, pages []pageFile, wholes []wholePage, index string) error {
	type file struct {
		rel string
		b   []byte
	}
	var files []file
	for _, p := range pages {
		files = append(files, file{p.id + ".md", []byte(p.md)}, file{filepath.Join("raw", p.id+".json"), p.raw})
		if p.labelRaw != nil {
			files = append(files, file{filepath.Join("raw", p.id+"-label.json"), p.labelRaw})
		}
	}
	for _, w := range wholes {
		files = append(files, file{filepath.Join(w.id, w.file+".md"), []byte(w.md)}, file{filepath.Join("raw", w.id, w.file+".json"), w.raw})
	}
	files = append(files, file{"index.md", []byte(index)})
	keep := map[string]bool{}
	for _, f := range files {
		keep[f.rel] = true
	}
	var dead []string
	for _, f := range files {
		if strings.HasSuffix(f.rel, ".md") {
			dead = append(dead, deadLinks(f.rel, string(f.b), func(target string) bool {
				return keep[filepath.Join(filepath.Dir(f.rel), target)]
			})...)
		}
	}
	if len(dead) > 0 {
		return errors.New(strings.Join(dead, "\n"))
	}
	for _, f := range files {
		path := filepath.Join(out, f.rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			return err
		}
		// #nosec G703 -- -out is the caller's own path; the map writes only where the caller pointed it
		if err := os.WriteFile(path, f.b, 0o600); err != nil {
			return err
		}
	}
	if err := sweep(out, keep); err != nil {
		return fmt.Errorf("sweep: %w", err)
	}
	return nil
}

// mdLink is a markdown link's target.
var mdLink = regexp.MustCompile(`\]\(([^)\s]+)\)`)

// deadLinks names each relative link target of md, the file name, that
// exists says is missing. A fenced block is quoted text: its links are
// not the page's.
func deadLinks(name, md string, exists func(target string) bool) []string {
	var dead []string
	fence := ""
	for _, line := range strings.Split(md, "\n") {
		t := strings.TrimLeft(line, " ")
		run := t[:len(t)-len(strings.TrimLeft(t, "`"))]
		switch {
		case fence == "" && len(run) >= 3:
			fence = run
			continue
		case fence != "" && t == run && len(run) >= len(fence):
			fence = ""
			continue
		case fence != "":
			continue
		}
		for _, m := range mdLink.FindAllStringSubmatch(line, -1) {
			target, _, _ := strings.Cut(m[1], "#")
			if target == "" || strings.Contains(target, "://") {
				continue
			}
			if !exists(target) {
				dead = append(dead, name+" links "+target+", which is not on disk")
			}
		}
	}
	return dead
}

// loadPolicy reads the factory tree the loader itself reads and answers
// the version captures pin; its commit is a hash of the tree's files, so
// the map names the policy it was regenerated from without a git probe.
func loadPolicy(dir string) (policy.Version, error) {
	files, err := policy.ReadDir(dir)
	if err != nil {
		return policy.Version{}, err
	}
	tree, err := factoryd.CheckTree(files, factoryd.ModelLadder{Start: "factory/" + policy.Small, Stronger: "factory/" + policy.Big}.Aliases())
	if err != nil {
		return policy.Version{}, fmt.Errorf("%s: rejected: %w", dir, err)
	}
	h := sha256.New()
	for _, name := range slices.Sorted(maps.Keys(files)) {
		h.Write([]byte(name))
		h.Write([]byte{0})
		h.Write(files[name])
	}
	return policy.Version{Commit: hex.EncodeToString(h.Sum(nil))[:12], Tree: tree}, nil
}

// moduleRoot walks up to the go.mod of the tool being run.
func moduleRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no go.mod above %s", dir)
		}
		dir = parent
	}
}

// gitSHA is the commit the permalinks point at.
func gitSHA(root string) (string, error) {
	out, err := exec.Command("git", "-C", root, "rev-parse", "HEAD").Output() // #nosec G204 -- the binary is fixed; only the -C path varies
	if err != nil {
		return "", fmt.Errorf("read the repo's HEAD: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// requireCleanTree refuses a dirty tree: the pages would claim a SHA
// that does not hold the code they were read from.
func requireCleanTree(root string) error {
	out, err := exec.Command("git", "-C", root, "status", "--porcelain").Output() // #nosec G204 -- the argv is fixed; only the -C path varies
	if err != nil {
		return fmt.Errorf("read the tree's status: %w", err)
	}
	if len(out) > 0 {
		return fmt.Errorf("the tree is dirty; commit before regenerating:\n%s", out)
	}
	return nil
}

// checkOpencodeVersion verifies the binary the loop modes drive is the
// pinned harness, so no page labels a drifted binary. The constant names
// the harness and its version; the binary reports the version alone.
func checkOpencodeVersion(bin, want string) error {
	out, err := exec.Command(bin, "--version").Output() // #nosec G204,G702 -- the caller's own pinned harness binary; the flag names a binary the caller chose
	if err != nil {
		return fmt.Errorf("read the opencode binary's version: %w", err)
	}
	version := want[strings.LastIndexByte(want, ' ')+1:]
	if !strings.Contains(string(out), version) {
		return fmt.Errorf("the opencode binary reports %q, want the pinned %s", strings.TrimSpace(string(out)), version)
	}
	return nil
}

// sweep removes the map's own files the registry no longer names, so a
// retired agent leaves no stale page behind. Only pages and raw twins
// go; anything else in the directory stays.
func sweep(out string, keep map[string]bool) error {
	dirs := []struct{ dir, prefix string }{{out, ""}, {filepath.Join(out, "raw"), "raw"}}
	for _, a := range registry {
		dirs = append(dirs,
			struct{ dir, prefix string }{filepath.Join(out, a.ID), a.ID},
			struct{ dir, prefix string }{filepath.Join(out, "raw", a.ID), filepath.Join("raw", a.ID)})
	}
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir.dir)
		if os.IsNotExist(err) {
			continue // an agent whose folder holds nothing yet
		}
		if err != nil {
			return err
		}
		for _, e := range entries {
			rel := filepath.Join(dir.prefix, e.Name())
			if e.IsDir() || keep[rel] || (!strings.HasSuffix(e.Name(), ".md") && !strings.HasSuffix(e.Name(), ".json")) {
				continue
			}
			if err := os.Remove(filepath.Join(dir.dir, e.Name())); err != nil {
				return err
			}
			fmt.Fprintf(os.Stderr, "agentdoc: swept %s\n", rel)
		}
	}
	return nil
}

// pageFile is one rendered page, its raw wire body and, for a Label
// step, the label call's body.
type pageFile struct {
	id, md   string
	raw      []byte
	labelRaw []byte
}

// directCaptureBodies picks the label call and the chat request from a
// direct capture's wire order: a Label step crosses both, every other
// step one chat request.
func directCaptureBodies(a Agent, recs []agentdoc.Recorded) ([]byte, agentdoc.Recorded, error) {
	if a.Label {
		if len(recs) != 2 {
			return nil, agentdoc.Recorded{}, fmt.Errorf("%d calls crossed the wire, want the label call and the chat request", len(recs))
		}
		return recs[0].Raw, recs[1], nil
	}
	if len(recs) != 1 {
		return nil, agentdoc.Recorded{}, fmt.Errorf("%d calls crossed the wire, want one", len(recs))
	}
	return nil, recs[0], nil
}
