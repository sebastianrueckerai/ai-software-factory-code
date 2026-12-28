package policy

import (
	"bytes"
	"fmt"
	"path"
	"strings"
	"unicode"
)

// UpdatePath is the file at the root of a project's repository that
// declares the commands of its update routine (pass update).
const UpdatePath = "factory/update.yaml"

// UpdateFile is factory/update.yaml: the two commands of the update
// routine and the hosts they reach. The factory runs them in a pod on the
// project's default image at main's head, with no model and no login but
// a read of the repository.
type UpdateFile struct {
	// List prints each unit that can move, one JSON object per line with
	// the strings name, from and to, and nothing else on stdout. A line may
	// add packages, the packages the unit moves as OSV names them, each an
	// object with the strings ecosystem and name, such as Go and stdlib:
	// the daily scan starts apply for the unit when it finds a
	// vulnerability in one. A line with held true is no unit: a line the
	// update never moves, at from while to is its newest version, which the
	// update's held card names. A line with failed, a string, is no unit
	// either: a move the command could not make, at from, and why, which
	// the scan card and the run's note name. It changes no file the
	// factory keeps: the factory resets the checkout after it.
	List []string `yaml:"list"`
	// Apply moves the units it is given by name, every unit when it is
	// given none, and writes the lock files. A name that cannot move is
	// left as it is. What it prints on stdout is the pull request's text.
	// Both commands hold each unit whose new pin is named in the JSON
	// object of the file UPDATE_REFUSED names: the pins the factory's
	// store could not copy, each with why.
	// UPDATE_SEEN names the versions the finder saw, and UPDATE_PINS the pins
	// that a unit must move to in place of its newest version
	// (docs/manual/operations.md, "Older versions").
	Apply []string `yaml:"apply"`
	// Egress are the hosts both commands reach on 443. A `*` stands inside
	// one label, as in Cilium's matchPattern, and never for a whole label.
	Egress []string `yaml:"egress,omitempty"`
	// Pins are the files whose lines hold the versions apply moves, by
	// their paths in the repository. The session of an update card may
	// not change them: the card's branch holds the move.
	Pins []string `yaml:"pins,omitempty"`
}

// Bounds of an update file.
const (
	maxUpdateArgs   = 16
	maxUpdateArg    = 256
	maxUpdateEgress = 64
)

// ParseUpdateFile decodes strictly (an unknown key is a finding) and returns
// the decode error or Validate's findings. A nil slice means the file is good.
func ParseUpdateFile(data []byte) (UpdateFile, []string) {
	var f UpdateFile
	if err := decodeOne(bytes.TrimSpace(data), &f, true); err != nil {
		return f, []string{"update.yaml: " + err.Error()}
	}
	return f, f.Validate()
}

// Validate returns one finding per breach.
func (f UpdateFile) Validate() []string {
	var out []string
	for _, c := range []struct {
		key  string
		args []string
	}{{"list", f.List}, {"apply", f.Apply}} {
		if len(c.args) == 0 || len(c.args) > maxUpdateArgs {
			out = append(out, fmt.Sprintf("update.yaml: %s is a command, 1 to %d words", c.key, maxUpdateArgs))
			continue
		}
		for i, a := range c.args {
			if a == "" || len(a) > maxUpdateArg || strings.ContainsFunc(a, unicode.IsControl) {
				out = append(out, fmt.Sprintf("update.yaml: %s word %d: 1 to %d characters without control characters", c.key, i+1, maxUpdateArg))
			}
		}
	}
	if len(f.Egress) > maxUpdateEgress {
		out = append(out, fmt.Sprintf("update.yaml: egress: at most %d hosts, found %d", maxUpdateEgress, len(f.Egress)))
	}
	for i, h := range f.Egress {
		if !UpdateHost(h) {
			out = append(out, fmt.Sprintf("update.yaml: egress %d: %q is no host name: lowercase labels joined by dots, a `*` only inside one label", i+1, h))
		}
		for _, o := range f.Egress[:i] {
			if o == h {
				out = append(out, fmt.Sprintf("update.yaml: egress %d: %q is given twice", i+1, h))
			}
		}
	}
	if len(f.Pins) > maxUpdateEgress {
		out = append(out, fmt.Sprintf("update.yaml: pins: at most %d files, found %d", maxUpdateEgress, len(f.Pins)))
	}
	for i, p := range f.Pins {
		if p == "" || path.IsAbs(p) || path.Clean(p) != p || p == ".." || strings.HasPrefix(p, "../") || strings.ContainsFunc(p, unicode.IsControl) {
			out = append(out, fmt.Sprintf("update.yaml: pins %d: %q is no file path inside the repository", i+1, p))
		}
	}
	return out
}

// UpdateHost says whether h is an egress entry of an update file: a host
// name, or one where a `*` stands for letters, digits and dashes inside a
// label that holds more than stars.
func UpdateHost(h string) bool {
	for _, l := range strings.Split(h, ".") {
		if strings.Trim(l, "*") == "" {
			return false
		}
	}
	return validHost(strings.ReplaceAll(h, "*", "x"))
}
