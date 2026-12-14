package textutil

import (
	"strings"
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

// OneLine is s on one line, whitespace collapsed; sanitize.Outbound, Applied
// to the whole issue or comment before it posts, neutralises any mention.
func OneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
