package textutil

import "strings"

// CodeSpan is s as a markdown code span whose delimiter is longer than any
// backtick run in s, padded where s starts or ends with a backtick.
func CodeSpan(s string) string {
	fence := strings.Repeat("`", LongestBackticks(s)+1)
	if strings.HasPrefix(s, "`") || strings.HasSuffix(s, "`") {
		s = " " + s + " "
	}
	return fence + s + fence
}

func LongestBackticks(s string) int {
	run, longest := 0, 0
	for _, c := range s {
		if c == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	return longest
}
