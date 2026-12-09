package factoryd

import (
	"testing"
)

// caseStore and caseIDs moved to the pg package with cases_pg_test.go;
// these copies stay for the tests still here that share them.

func caseStore(t *testing.T) *PGStore {
	t.Helper()
	s := pgStore(t, "cases", `TRUNCATE cases CASCADE`)
	return s
}

func caseIDs(cs []Case) []int64 {
	var out []int64
	for _, c := range cs {
		out = append(out, c.ID)
	}
	return out
}
