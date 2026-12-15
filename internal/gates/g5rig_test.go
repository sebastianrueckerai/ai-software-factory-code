package gates_test

// g5commit moves the card's head to a commit that adds files.
func (g *gateRig) g5commit(files map[string]string) {
	g.t.Helper()
	g.head = g.fj.Commit(repoFull, "card", "more of the card's work", files)
}
