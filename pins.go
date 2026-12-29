// Package pins holds the repository's lists of outside inputs as compiled
// in: upstream-files.txt and upstream-images.txt. Go code that needs a pin
// reads it here, so an update changes the lists and no Go source. ParseFiles
// and ParseImages read any copy of the lists, a pushed head's among them.
package pins

import (
	_ "embed"
	"errors"
	"fmt"
	"iter"
	"regexp"
	"slices"
	"strings"
)

var (
	//go:embed upstream-files.txt
	filesList string
	//go:embed upstream-images.txt
	imagesList string
)

// StoreGeneric is the store's generic package registry, where a line of
// upstream-files.txt is copied to <package>/<version>/<file>.
const StoreGeneric = "https://git.aisoftwarefactory.world/api/packages/upstream/generic/"

// File is one line of upstream-files.txt: a file's package name, version,
// file name, URL and sha256, then the update's words as an image line
// takes them (Rule, Reach and Group as Image's).
type File struct {
	Package, Version, Name, URL, SHA256, Rule, Reach, Group string
}

// StorePath is the line's <package>/<version>/<file> under StoreGeneric.
func (f File) StorePath() string { return f.Package + "/" + f.Version + "/" + f.Name }

// StoreURL is the store's copy of the line.
func (f File) StoreURL() string { return StoreGeneric + f.StorePath() }

// String is the line as the list writes it.
func (f File) String() string {
	return strings.TrimSpace(strings.Join([]string{f.Package, f.Version, f.Name, f.URL, f.SHA256, ruleWords(f.Rule, f.Reach, f.Group)}, " "))
}

// Image is one line of upstream-images.txt. Ref is an image or OCI chart,
// name:tag@sha256:<digest>, or a file, https URL@sha256:<sha256>. Kind is
// "", "bootstrap", "helm" or "onto"; Onto is an onto line's base image,
// name:tag. Rule is the update's word for the line (cmd/upstream-bump):
// "", RulePatch, RuleMajor or RuleHold. Reach is how far one move
// goes, "", ReachStep, ReachMinorOf and an image's name, or ReachNamedBy and
// an image's or a package's.
// Group is the name of the line's group, "" for a line of its own.
type Image struct {
	Ref, Kind, Onto, Rule, Reach, Group string
}

// The words after a line's reference and its kind that refine how the
// update moves it: patch keeps it in its minor, major lets it move to a
// newer major, and hold never moves it. A line moves inside its major unless
// it names major. A part that holds state names major only once the infra
// project's file says restore: proven for it, since the rollback of an image does
// not roll back its data: its move then makes a backup first and restores it after
// a failure. The major of any other such part is a human's decision.
// Then step or minor-of <image> bounds one move inside the major: step goes
// at most to the next minor, for a part whose makers support no longer jump,
// and minor-of at most to the minor of that image's line in the images'
// list, for a tool of that part.
// named-by <image or package> has no version of its own to look for: the line takes
// the version that the release of that image, or of that package of the files' list,
// names for it, and moves with that line alone, as a line of its group. So only hold stands before it, and no group
// after it.
// Then group <name> puts the line in a group: the lines of both lists that
// name one group move together, to one version, and a held line holds its
// whole group.
const (
	RulePatch = "patch"
	RuleMajor = "major"
	RuleHold  = "hold"

	ReachStep    = "step"
	ReachMinorOf = "minor-of "
	ReachNamedBy = "named-by "
)

// parseRule reads the words after a line's reference and its kind: nothing,
// patch, major or hold, then nothing, or with no rule or hold step or
// minor-of <image>, then nothing or group <name>, or named-by <image or package>
// alone.
func parseRule(rest []string) (rule, reach, group string, ok bool) {
	if len(rest) > 0 && slices.Contains([]string{RulePatch, RuleMajor, RuleHold}, rest[0]) {
		rule, rest = rest[0], rest[1:]
	}
	if rule == "" || rule == RuleHold {
		switch {
		case len(rest) > 0 && rest[0] == ReachStep:
			reach, rest = ReachStep, rest[1:]
		case len(rest) > 1 && rest[0]+" " == ReachMinorOf:
			reach, rest = ReachMinorOf+rest[1], rest[2:]
		case len(rest) == 2 && rest[0]+" " == ReachNamedBy:
			return rule, ReachNamedBy + rest[1], "", true
		}
	}
	switch {
	case len(rest) == 0:
		return rule, reach, "", true
	case len(rest) == 2 && rest[0] == "group":
		return rule, reach, rest[1], true
	}
	return "", "", "", false
}

// ruleWords is parseRule's words again.
func ruleWords(rule, reach, group string) string {
	words := []string{rule, reach}
	if group != "" {
		words = append(words, "group "+group)
	}
	return strings.Join(slices.DeleteFunc(words, func(w string) bool { return w == "" }), " ")
}

var hex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ParseFiles returns the well-formed lines of an upstream-files.txt and an
// error naming each other line with the shape it wants.
func ParseFiles(list string) ([]File, error) {
	var out []File
	var errs []error
	for line, f := range listLines(list) {
		rule, reach, group, ok := parseRule(f[min(5, len(f)):])
		if len(f) < 5 || !ok || strings.HasPrefix(reach, ReachNamedBy) || !strings.HasPrefix(f[3], "https://") || !hex64.MatchString(f[4]) {
			errs = append(errs, fmt.Errorf("%q: want <package> <version> <file> <https URL> <64 hex of the file's sha256>, then nothing, patch, major or hold, then nothing, step or minor-of <image>, then nothing or group <name>", line))
			continue
		}
		l := File{Package: f[0], Version: f[1], Name: f[2], URL: f[3], SHA256: f[4], Rule: rule, Reach: reach, Group: group}
		if strings.Contains(l.Package+l.Version+l.Name, "/") || l.Name != l.URL[strings.LastIndex(l.URL, "/")+1:] {
			errs = append(errs, fmt.Errorf("%q: the store takes generic/<package>/<version>/<file>, the file its URL's name", line))
			continue
		}
		out = append(out, l)
	}
	return out, errors.Join(errs...)
}

// ParseImages returns the well-formed lines of an upstream-images.txt and an
// error naming each other line with the shape it wants. A line named-by an image
// that no line with a version of its own holds is none. A name without a slash is a
// package of upstream-files.txt, which the bump looks for.
func ParseImages(list string) ([]Image, error) {
	var out []Image
	var errs []error
	for line, f := range listLines(list) {
		l, rest := Image{Ref: f[0]}, f[1:]
		switch {
		case len(rest) > 0 && (rest[0] == "bootstrap" || rest[0] == "helm"):
			l.Kind, rest = rest[0], rest[1:]
		case len(rest) > 1 && rest[0] == "onto":
			l.Kind, l.Onto, rest = rest[0], rest[1], rest[2:]
		}
		var ok bool
		if l.Rule, l.Reach, l.Group, ok = parseRule(rest); !ok {
			errs = append(errs, fmt.Errorf("%q: want a reference, then nothing, bootstrap, helm or onto <name>:<tag>, then nothing, patch, major or hold, then nothing, step or minor-of <image>, then nothing or group <name>, or after nothing or hold named-by <image or package> alone", line))
			continue
		}
		out = append(out, l)
	}
	leads := map[string]bool{}
	for _, l := range out {
		if !strings.HasPrefix(l.Reach, ReachNamedBy) {
			leads[l.name()] = true
		}
	}
	out = slices.DeleteFunc(out, func(l Image) bool {
		of, follows := strings.CutPrefix(l.Reach, ReachNamedBy)
		if !follows || leads[of] || !strings.Contains(of, "/") {
			return false
		}
		errs = append(errs, fmt.Errorf("%q: named-by names %s, and no line with a version of its own is that image", l.Ref, of))
		return true
	})
	return out, errors.Join(errs...)
}

// name is the image of l without its tag and digest.
func (l Image) name() string {
	ref, _, _ := strings.Cut(l.Ref, "@")
	return ref[:max(strings.LastIndex(ref, ":"), 0)]
}

// listLines yields each line of a list that is neither blank nor a comment,
// with its fields.
func listLines(list string) iter.Seq2[string, []string] {
	return func(yield func(string, []string) bool) {
		for line := range strings.Lines(list) {
			line = strings.TrimSuffix(line, "\n")
			f := strings.Fields(line)
			if len(f) == 0 || strings.HasPrefix(f[0], "#") {
				continue
			}
			if !yield(line, f) {
				return
			}
		}
	}
}

var (
	files  = mustParse("upstream-files.txt", filesList, ParseFiles)
	images = mustParse("upstream-images.txt", imagesList, ParseImages)
)

func mustParse[T any](name, list string, parse func(string) ([]T, error)) []T {
	v, err := parse(list)
	if err != nil {
		panic(fmt.Sprintf("%s:\n%v", name, err))
	}
	return v
}

// ListFiles is the two lists as compiled in, by their file names: the
// copies the schema copy keeps at the root of the infra repository.
func ListFiles() map[string][]byte {
	return map[string][]byte{"upstream-images.txt": []byte(imagesList), "upstream-files.txt": []byte(filesList)}
}

// Files is upstream-files.txt's lines.
func Files() []File { return slices.Clone(files) }

// FileOf is upstream-files.txt's first line of package pkg, the zero File
// when no line names it.
func FileOf(pkg string) File {
	if i := slices.IndexFunc(files, func(f File) bool { return f.Package == pkg }); i >= 0 {
		return files[i]
	}
	return File{}
}

// Images is upstream-images.txt's lines.
func Images() []Image { return slices.Clone(images) }
