package casekinds

// Who is rung as a refusal names it.
func Who(rung int) string {
	return []string{"the factory", "the check-in", "the factory agent", "the human"}[min(max(rung, 0), 3)]
}
