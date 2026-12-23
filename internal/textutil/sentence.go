package textutil

import "regexp"

var (
	sentenceEnd  = regexp.MustCompile(`([.!?]+\s+)\p{Lu}`)
	abbreviation = regexp.MustCompile(`(?i)\b(?:e\.g|i\.e)$`)
)

// SentenceBreaks are the ends of text's sentences before its last, each
// the punctuation and the space as a submatch: a full stop, a question
// mark or an exclamation mark before a capital, never after e.g. or i.e.
func SentenceBreaks(text string) [][]int {
	var out [][]int
	for _, m := range sentenceEnd.FindAllStringSubmatchIndex(text, -1) {
		if !abbreviation.MatchString(text[:m[2]]) {
			out = append(out, m)
		}
	}
	return out
}

// FirstSentence is s up to the end of its first sentence.
func FirstSentence(s string) string {
	if b := SentenceBreaks(s); len(b) > 0 {
		return s[:b[0][2]+1]
	}
	return s
}
