package main

// upstream-bump is the factory's own repository's update (factory/update.yaml):
// it moves the pins of the repository in its directory to the newest release
// of their lines (internal/bump; the plugin's npm packages cross-spawn,
// effect, toml and zod, unit plugin-npm, by overrides in its package.json,
// over the npm registry), then go.mod's govulncheck tool by `go get` and
// the plugin's lockfile by `npm install --package-lock-only
// --ignore-scripts`: no code of a dependency runs. list writes the move of
// every unit and prints each unit that moved as one JSON line with its name,
// from and to. apply writes the move of the named units, every unit when it
// names none, and prints the pull request's text. The file UPDATE_REFUSED
// names, when set, is a JSON object of the pins the store did not take, each
// key's why (bump.Bump): their units stay. govulncheck's module moves only
// when apply names govulncheck or names none.
//
//	upstream-bump [-C dir] list
//	upstream-bump [-C dir] apply [unit...]

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/bump"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

func main() {
	dir := flag.String("C", ".", "the repository's directory")
	flag.Parse()
	var refused map[string]string
	if f := os.Getenv("UPDATE_REFUSED"); f != "" {
		b, err := os.ReadFile(f) // #nosec G304 G703 -- UPDATE_REFUSED is the path the factory itself sets in the update pod
		if err == nil {
			err = json.Unmarshal(b, &refused)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "upstream-bump: UPDATE_REFUSED: %v\n", err)
			os.Exit(1)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	w := &bump.Web{Client: &http.Client{Timeout: 10 * time.Minute}}
	os.Exit(run(ctx, *dir, flag.Args(), refused, w, command, os.Stdout, os.Stderr))
}

// command runs name with args in dir, its output on stderr, and returns
// that output's tail on failure.
func command(ctx context.Context, dir, name string, args ...string) error {
	var out bytes.Buffer
	c := exec.CommandContext(ctx, name, args...) // #nosec G204 -- go and npm with fixed arguments
	c.Dir, c.Stdout, c.Stderr = dir, io.MultiWriter(os.Stderr, &out), io.MultiWriter(os.Stderr, &out)
	if err := c.Run(); err != nil {
		return fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, textutil.Tail(strings.TrimSpace(out.String()), 600))
	}
	return nil
}

var vulnRequire = regexp.MustCompile(`golang\.org/x/vuln (v\S+)`)

func run(ctx context.Context, dir string, args []string, refused map[string]string, w *bump.Web, cmd func(ctx context.Context, dir, name string, args ...string) error, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "list" && args[0] != "apply" || args[0] == "list" && len(args) > 1 {
		fmt.Fprintln(stderr, "usage: upstream-bump [-C dir] list | apply [unit...]")
		return 2
	}
	names := args[1:]
	files := map[string]string{}
	for _, p := range bump.Files {
		b, err := os.ReadFile(filepath.Join(dir, p)) // #nosec G304 -- the repository's own files
		if err != nil {
			fmt.Fprintf(stderr, "upstream-bump: %v\n", err)
			return 1
		}
		files[p] = string(b)
	}
	changed, report := bump.Bump(ctx, w, files, refused, names)
	for p, s := range changed {
		if err := os.WriteFile(filepath.Join(dir, p), []byte(s), 0o644); err != nil { // #nosec G306 -- a repository file
			fmt.Fprintf(stderr, "upstream-bump: %v\n", err)
			return 1
		}
	}
	if len(names) == 0 || slices.Contains(names, bump.Govulncheck) {
		if err := cmd(ctx, dir, "go", "get", "-tool", "golang.org/x/vuln/cmd/govulncheck@latest"); err != nil {
			report.Failed = append(report.Failed, err.Error())
		}
	}
	if _, ok := changed["opencode-plugin/package.json"]; ok {
		if err := cmd(ctx, filepath.Join(dir, "opencode-plugin"), "npm", "install", "--package-lock-only", "--ignore-scripts", "--no-audit", "--no-fund"); err != nil {
			report.Failed = append(report.Failed, err.Error())
		}
	}
	mod, err := os.ReadFile(filepath.Join(dir, "go.mod")) // #nosec G304 -- the repository's own file
	if err != nil {
		fmt.Fprintf(stderr, "upstream-bump: %v\n", err)
		return 1
	}
	was, now := vulnRequire.FindStringSubmatch(files["go.mod"]), vulnRequire.FindStringSubmatch(string(mod))
	if was != nil && now != nil && was[1] != now[1] {
		report.Moved = append(report.Moved, fmt.Sprintf("golang.org/x/vuln %s → %s, govulncheck's module", was[1], now[1]))
		report.Groups = append(report.Groups, bump.Move{Group: bump.Govulncheck, From: was[1], To: now[1]})
	}
	if args[0] == "apply" {
		fmt.Fprint(stdout, report.Text())
		return 0
	}
	fmt.Fprint(stderr, report.Text())
	enc := json.NewEncoder(stdout)
	for _, m := range report.Groups {
		if err := enc.Encode(listLine(m)); err != nil {
			fmt.Fprintf(stderr, "upstream-bump: %v\n", err)
			return 1
		}
	}
	return 0
}

// listLine is unit m's line of the list: its name, from and to, and the
// packages it moves as OSV names them. Group go moves go.mod's toolchain,
// so the Go standard library.
func listLine(m bump.Move) map[string]any {
	line := map[string]any{"name": m.Group, "from": m.From, "to": m.To}
	if m.Group == bump.GoGroup {
		line["packages"] = []map[string]string{{"ecosystem": "Go", "name": "stdlib"}}
	}
	if m.Group == bump.PluginNPMGroup {
		pkgs := make([]map[string]string, len(bump.PluginNpmPkgs))
		for i, p := range bump.PluginNpmPkgs {
			pkgs[i] = map[string]string{"ecosystem": "npm", "name": p}
		}
		line["packages"] = pkgs
	}
	return line
}
