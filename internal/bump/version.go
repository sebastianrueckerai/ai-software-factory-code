// Package bump moves the pins of the factory's outside inputs to the
// newest release of their lines: the update's lookup, run by
// cmd/upstream-bump in the update pod.
package bump

import (
	"cmp"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	pins "github.com/sebastianrueckerai/ai-software-factory-code"
)

// dotted is a version's numbers: at least two, joined by dots. A tag with
// one number (3, 22-bookworm-slim) names a line, not a version.
var dotted = regexp.MustCompile(`\d+(?:\.\d+)+`)

type version struct {
	prefix, suffix string
	nums           []int
}

// parseVersion reads tag as a version. An image tag's numbers start it,
// after an optional v; a release tag's may follow any prefix
// (temporal-1.8.0, histogram-quantile/v0.0.1).
func parseVersion(tag string, release bool) (version, bool) {
	at := dotted.FindStringIndex(tag)
	if at == nil {
		return version{}, false
	}
	v := version{prefix: tag[:at[0]], suffix: tag[at[1]:]}
	if !release && v.prefix != "" && v.prefix != "v" {
		return version{}, false
	}
	for _, n := range strings.Split(tag[at[0]:at[1]], ".") {
		i, err := strconv.Atoi(n)
		if err != nil {
			return version{}, false
		}
		v.nums = append(v.nums, i)
	}
	return v, true
}

// kin: same prefix, suffix and number of parts. A pre-release differs in
// its suffix, so it is never kin of a release.
func (v version) kin(o version) bool {
	return v.prefix == o.prefix && v.suffix == o.suffix && len(v.nums) == len(o.nums)
}

// line is the versions one member of a group may take: by its key, each
// tag of the member's line no older than its own. A version's key is its
// numbers (1.26.11 of go1.26.11, v1.26.11 and 1.26.11-bookworm), so the
// members of a group meet on a key, and a tag that is no version is its
// own key. A member with no list of versions has at nil: it takes the
// group's key.
type line struct {
	at map[string]string
	// top is the newest major and minor one move of the member may reach
	// (its Reach), nil without a bound.
	top []int
}

// beyond reports whether nums, a version's numbers, is past l's top.
func (l line) beyond(nums []int) bool {
	return l.top != nil && slices.Compare(nums[:min(len(nums), len(l.top))], l.top) > 0
}

// lineOf is cur's line among tags, and the newest kin tag the line leaves
// out, "" for none: a newer major, or with patch or round a newer minor. A
// line is cur's first number, with patch or round its first two, with
// major none: every newer version. top, when set, ends the line at that
// major and minor. A tag that is no version is its own line.
func lineOf(cur string, tags []string, release bool, rule string, top []int) (l line, newer string) {
	c, ok := parseVersion(cur, release)
	if !ok {
		return line{at: map[string]string{cur: cur}}, ""
	}
	keep := 1
	switch rule {
	case pins.RulePatch, pins.RuleRound:
		keep = 2
	case pins.RuleMajor:
		keep = 0
	}
	l = line{at: map[string]string{joinNums(c.nums): cur}, top: top}
	var other version
	for _, tag := range tags {
		v, ok := parseVersion(tag, release)
		if !ok || !c.kin(v) {
			continue
		}
		if slices.Equal(v.nums[:min(keep, len(v.nums))], c.nums[:min(keep, len(c.nums))]) && !l.beyond(v.nums) {
			if slices.Compare(v.nums, c.nums) > 0 {
				l.at[joinNums(v.nums)] = tag
			}
		} else if slices.Compare(v.nums, c.nums) > 0 && (other.nums == nil || slices.Compare(v.nums, other.nums) > 0) {
			other, newer = v, tag
		}
	}
	return l, newer
}

// newest is the newest key of l.
func (l line) newest() string {
	return slices.MaxFunc(slices.Collect(maps.Keys(l.at)), compareKeys)
}

// compareKeys orders two keys of versions by their numbers.
func compareKeys(a, b string) int {
	return slices.Compare(keyNums(a), keyNums(b))
}

func keyNums(key string) []int {
	var nums []int
	for _, n := range strings.Split(key, ".") {
		i, err := strconv.Atoi(n)
		if err != nil {
			return nil
		}
		nums = append(nums, i)
	}
	return nums
}

// npmVersion is an npm version's three numbers and its prerelease
// identifiers. ok is false for any other text.
func npmVersion(v string) (nums []int, pre []string, ok bool) {
	core, p, hasPre := strings.Cut(v, "-")
	if nums = keyNums(core); len(nums) != 3 {
		return nil, nil, false
	}
	if hasPre {
		pre = strings.Split(p, ".")
	}
	return nums, pre, true
}

// npmCompare orders two npm versions as semver does: by their numbers, a
// prerelease below its release, then by the prerelease identifiers, a
// number below a word and numbers by value.
func npmCompare(a, b string) int {
	an, ap, _ := npmVersion(a)
	bn, bp, _ := npmVersion(b)
	if c := slices.Compare(an, bn); c != 0 {
		return c
	}
	if len(ap) == 0 || len(bp) == 0 {
		return cmp.Compare(len(bp), len(ap))
	}
	for i := range min(len(ap), len(bp)) {
		x, xerr := strconv.Atoi(ap[i])
		y, yerr := strconv.Atoi(bp[i])
		c := strings.Compare(ap[i], bp[i])
		switch {
		case xerr == nil && yerr == nil:
			c = cmp.Compare(x, y)
		case xerr == nil:
			c = -1
		case yerr == nil:
			c = 1
		}
		if c != 0 {
			return c
		}
	}
	return cmp.Compare(len(ap), len(bp))
}

// Reaches reports whether version at is fixed or a newer one, by semver, each
// with or without its v. A text that is no such version reaches nothing.
func Reaches(at, fixed string) bool {
	at, fixed = strings.TrimPrefix(at, "v"), strings.TrimPrefix(fixed, "v")
	_, _, ok := npmVersion(at)
	_, _, is := npmVersion(fixed)
	return ok && is && npmCompare(at, fixed) >= 0
}

func joinNums(nums []int) string {
	s := make([]string, len(nums))
	for i, n := range nums {
		s[i] = strconv.Itoa(n)
	}
	return strings.Join(s, ".")
}

// Newest is the newest tag of cur's major among tags, never older than
// cur, and the newest kin tag of a newer major, as lineOf.
func Newest(cur string, tags []string, release bool) (pick, newer string) {
	l, newer := lineOf(cur, tags, release, "", nil)
	return l.at[l.newest()], newer
}

// debianLess orders two Debian package versions as dpkg does, the epoch
// aside: runs of digits compare as numbers, other runs character by
// character with letters before other characters and ~ before all, even
// the end.
func debianLess(a, b string) bool {
	order := func(s string, i int) int {
		switch {
		case i >= len(s) || s[i] >= '0' && s[i] <= '9':
			return 0
		case s[i] == '~':
			return -1
		case s[i] >= 'a' && s[i] <= 'z' || s[i] >= 'A' && s[i] <= 'Z':
			return int(s[i])
		}
		return int(s[i]) + 256
	}
	digit := func(s string, i int) bool { return i < len(s) && s[i] >= '0' && s[i] <= '9' }
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		for i < len(a) && !digit(a, i) || j < len(b) && !digit(b, j) {
			if x, y := order(a, i), order(b, j); x != y {
				return x < y
			}
			i, j = i+1, j+1
		}
		x, y := 0, 0
		for ; digit(a, i); i++ {
			x = x*10 + int(a[i]-'0')
		}
		for ; digit(b, j); j++ {
			y = y*10 + int(b[j]-'0')
		}
		if x != y {
			return x < y
		}
	}
	return false
}
