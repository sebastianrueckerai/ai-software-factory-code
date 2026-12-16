package textutil

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Truncate keeps at most s's first n bytes, cut on a character boundary and
// marked "…" when cut. With n == 0 a non-empty s yields just "…", and a
// negative n panics.
func Truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

// Tail keeps at most s's last n bytes, cut on a character boundary and
// marked "…" in front when cut.
func Tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	i := len(s) - n
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return "…" + s[i:]
}

// OneLine is s on one line, whitespace collapsed; sanitize.Outbound, applied
// to the whole issue or comment before it posts, neutralises any mention.
func OneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// Capitalize is s with its first letter up.
func Capitalize(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if n == 0 {
		return s
	}
	return string(unicode.ToUpper(r)) + s[n:]
}

// FirstLine is an objective's first line: the issue and pull request title.
func FirstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return strings.TrimSpace(line)
}

// Clip cuts s to n runes without splitting one.
func Clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// WordCut is s cut at a word to n runes and marked "…" when it is longer.
func WordCut(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	cut := string(r[:n])
	if i := strings.LastIndex(cut, " "); i > 0 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,;:.") + "…"
}

// Sentence is s trimmed and ending in a full stop, unless it ends in one
// or another stop of its own.
func Sentence(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || strings.HasSuffix(s, ".") || strings.HasSuffix(s, "!") || strings.HasSuffix(s, "?") {
		return s
	}
	return s + "."
}
