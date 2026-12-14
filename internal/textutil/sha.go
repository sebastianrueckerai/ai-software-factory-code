package textutil

// ShortSHA is commit sha as a line names it, its first seven characters.
func ShortSHA(sha string) string {
	return sha[:min(len(sha), 7)]
}
