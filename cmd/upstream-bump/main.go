package main

// upstream-bump is the factory's own repository's update (factory/update.yaml):
// it moves the pins of the repository in its directory to the newest release
// of their lines (internal/bump; the plugin's npm packages cross-spawn,
// effect, toml and zod, unit plugin-npm, by overrides in its package.json,
// over the npm registry; go.mod's direct requirements by families, over the
// Go module proxy, and go.sum by `go mod tidy` after each family's move: a
// family whose tidy fails stays), then the plugin's lockfile by `npm
// install --package-lock-only --ignore-scripts --before=<3 days ago>`: no code
// of a dependency runs, and no version that npm picks by itself is younger than 3
// days, or than the newest version that the move names (Web.NPMBefore). list writes the move of every unit and prints each unit that moved
// as one JSON line with its name, from and to, then each unit it could not
// move or look up with failed, the error, and no to when the lookup gave
// none, then each held line the update round
// moves that has a newer version, or for a line of rule round a newer
// minor of its major (bump.Report.Behind), with held true.
// apply writes the move of the named units, every unit when it names none,
// and prints the pull request's text. The file
// UPDATE_REFUSED names, when set, is a JSON object of the pins the store did
// not take, each key's why (bump.Bump): their units stay. The file
// UPDATE_SEEN names holds the versions the finder saw, by unit, the newest
// first, each with to, its pins and old when the unit may move to it
// (bump.Known): list then adds to a unit's line pins and main, the exact pins of
// the version it lists and of main's, and aged, the newest old version that its
// maker still offers and main does not have yet. The file UPDATE_PINS names
// holds pins by unit: both commands move such a unit to them and to no other
// version. -held apply is
// the update round's, from the command line alone: it moves the held lines
// and the lines of rule round it names (bump.MoveHeld), name or name:tag,
// and prints each moved line, then the round's arguments, the Talos
// installer's and Kubernetes's versions; a name of no such line writes
// nothing and fails. The update
// pod names units after apply, where a flag is refused.
//
//	upstream-bump [-C dir] list
//	upstream-bump [-C dir] apply [unit...]
//	upstream-bump [-C dir] -held apply name[:tag]...

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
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

	pins "github.com/sebastianrueckerai/ai-software-factory-code"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/bump"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

func main() {
	dir := flag.String("C", ".", "the repository's directory")
	held := flag.Bool("held", false, "apply moves the held and round lines it names: the update round's move")
	flag.Parse()
	var refused map[string]string
	var known bump.Known
	for env, v := range map[string]any{"UPDATE_REFUSED": &refused, "UPDATE_SEEN": &known.Seen, "UPDATE_PINS": &known.Pins} {
		f := os.Getenv(env)
		if f == "" {
			continue
		}
		b, err := os.ReadFile(f) // #nosec G304 G703 -- the paths the factory itself sets in the update pod
		if err == nil {
			err = json.Unmarshal(b, v)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "upstream-bump: %s: %v\n", env, err)
			os.Exit(1)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	w := &bump.Web{Client: &http.Client{Timeout: 10 * time.Minute}}
	os.Exit(run(ctx, *dir, flag.Args(), *held, refused, known, w, command, os.Stdout, os.Stderr))
}

// command runs name with args in dir, its output on stderr, and returns
// that output's tail on failure, each URL's query cut: a proxy's redirect
// is a signed URL.
func command(ctx context.Context, dir, name string, args ...string) error {
	var out bytes.Buffer
	c := exec.CommandContext(ctx, name, args...) // #nosec G204 -- go and npm with fixed arguments
	c.Dir, c.Stdout, c.Stderr = dir, io.MultiWriter(os.Stderr, &out), io.MultiWriter(os.Stderr, &out)
	if err := c.Run(); err != nil {
		tail := urlQuery.ReplaceAllString(strings.TrimSpace(out.String()), "?…")
		return fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, textutil.Tail(tail, 600))
	}
	return nil
}

var urlQuery = regexp.MustCompile(`\?[^\s"'?]*=[^\s"']*`)

// tidy is Web.Tidy in dir with cmd: it writes goMod and runs go mod tidy,
// and puts go.mod and go.sum back when tidy fails.
func tidy(dir string, cmd func(ctx context.Context, dir, name string, args ...string) error) func(context.Context, string) (string, string, error) {
	return func(ctx context.Context, goMod string) (string, string, error) {
		was := map[string][]byte{}
		for _, p := range []string{"go.mod", "go.sum"} {
			b, err := os.ReadFile(filepath.Join(dir, p)) // #nosec G304 -- the repository's own files
			if err != nil {
				return "", "", err
			}
			was[p] = b
		}
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0o644); err != nil { // #nosec G306 -- a repository file
			return "", "", err
		}
		if err := cmd(ctx, dir, "go", "mod", "tidy"); err != nil {
			for p, b := range was {
				err = errors.Join(err, os.WriteFile(filepath.Join(dir, p), b, 0o644)) // #nosec G306 -- a repository file
			}
			return "", "", err
		}
		mod, err := os.ReadFile(filepath.Join(dir, "go.mod")) // #nosec G304 -- the repository's own files
		if err != nil {
			return "", "", err
		}
		sum, err := os.ReadFile(filepath.Join(dir, "go.sum")) // #nosec G304 -- the repository's own files
		return string(mod), string(sum), err
	}
}

const pluginPackage = "opencode-plugin/package.json"

// youngest is the least age of a version that npm picks by itself.
const youngest = 3 * 24 * time.Hour

func run(ctx context.Context, dir string, args []string, held bool, refused map[string]string, known bump.Known, w *bump.Web, cmd func(ctx context.Context, dir, name string, args ...string) error, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "list" && args[0] != "apply" || args[0] == "list" && (len(args) > 1 || held) || held && len(args) == 1 ||
		slices.ContainsFunc(args[1:], func(a string) bool { return strings.HasPrefix(a, "-") }) {
		fmt.Fprintln(stderr, "usage: upstream-bump [-C dir] list | apply [unit...] | -held apply name[:tag]...")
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
	w.Tidy = tidy(dir, cmd)
	var changed map[string]string
	var report bump.Report
	if held {
		if changed, report = bump.MoveHeld(ctx, w, files, refused, names); len(report.Failed) > 0 {
			fmt.Fprint(stderr, report.Text())
			return 1
		}
	} else {
		changed, report = bump.Bump(ctx, w, files, refused, names, known)
	}
	for p, s := range changed {
		if err := os.WriteFile(filepath.Join(dir, p), []byte(s), 0o644); err != nil { // #nosec G306 -- a repository file
			fmt.Fprintf(stderr, "upstream-bump: %v\n", err)
			return 1
		}
	}
	if pkg, ok := changed[pluginPackage]; ok {
		before, err := w.NPMBefore(ctx, files[pluginPackage], pkg, time.Now().Add(-youngest))
		if err == nil {
			err = cmd(ctx, filepath.Join(dir, filepath.Dir(pluginPackage)), "npm", "install", "--package-lock-only", "--ignore-scripts", "--no-audit", "--no-fund", "--before="+before.UTC().Format(time.RFC3339))
		}
		if err != nil {
			if args[0] == "apply" {
				// package.json without its lock file is no move: the unit is
				// tried again
				fmt.Fprintf(stderr, "upstream-bump: %v\n", err)
				return 1
			}
			report.Failed = append(report.Failed, err.Error())
		}
	}
	if held {
		for _, l := range report.Moved {
			fmt.Fprintln(stdout, l)
		}
		fmt.Fprintln(stdout, roundLine(cmp.Or(changed["upstream-images.txt"], files["upstream-images.txt"])))
		return 0
	}
	if args[0] == "apply" {
		fmt.Fprint(stdout, report.Text())
		return 0
	}
	fmt.Fprint(stderr, report.Text())
	enc := json.NewEncoder(stdout)
	lines := make([]map[string]any, 0, len(report.Groups)+len(report.Kept)+len(report.Behind))
	for _, m := range report.Groups {
		line := listLine(m)
		if e, ok := report.Exact[m.Group]; ok {
			line["pins"], line["main"] = e.Pins, e.Main
			if e.Aged != nil {
				line["aged"] = map[string]string{"to": e.Aged.To, "pins": e.Aged.Pins}
			}
		}
		lines = append(lines, line)
	}
	for _, k := range report.Kept {
		line := listLine(k.Move)
		line["failed"] = k.Why
		lines = append(lines, line)
	}
	for _, m := range report.Behind {
		lines = append(lines, map[string]any{"name": m.Group, "from": m.From, "to": m.To, "held": true})
	}
	for _, l := range lines {
		if err := enc.Encode(l); err != nil {
			fmt.Fprintf(stderr, "upstream-bump: %v\n", err)
			return 1
		}
	}
	return 0
}

// roundLine is the update round's arguments at images, the images' list:
// the Talos installer's version and Kubernetes's, as bases/local/base NAME
// round takes them in the infra repository.
func roundLine(images string) string {
	lines, _ := pins.ParseImages(images)
	var talos, k8s string
	for _, l := range lines {
		ref, _, _ := strings.Cut(l.Ref, "@")
		name, tag, _ := strings.Cut(ref, ":")
		switch {
		case strings.HasPrefix(name, "factory.talos.dev/installer/"):
			talos = tag
		case name == "registry.k8s.io/kube-apiserver":
			k8s = tag
		}
	}
	return "round " + talos + " " + k8s
}

// listLine is unit m's line of the list: its name, from and to, and the
// packages it moves as OSV names them. Group go moves go.mod's toolchain,
// so the Go standard library, and a family of go.mod's libraries its
// modules.
func listLine(m bump.Move) map[string]any {
	line := map[string]any{"name": m.Group}
	for key, v := range map[string]string{"from": m.From, "to": m.To} {
		if v != "" {
			line[key] = v
		}
	}
	if m.Group == bump.GoGroup {
		line["packages"] = []map[string]string{{"ecosystem": "Go", "name": "stdlib"}}
	}
	if len(m.Modules) > 0 {
		pkgs := make([]map[string]string, len(m.Modules))
		for i, p := range m.Modules {
			pkgs[i] = map[string]string{"ecosystem": "Go", "name": p}
		}
		line["packages"] = pkgs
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
