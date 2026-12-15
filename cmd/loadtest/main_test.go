package main

import (
	"os"
	"strings"
	"testing"
)

// The rows the gates read carry whole seconds, so a bound inside the run's first second drops
// every card filed in it. The run's bound is the whole second it started in, taken inclusively.
func TestTheRunsBoundTakesItsFirstSecond(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range strings.Split(string(src), "\n") {
		if strings.Contains(line, "_at > '") || strings.Contains(line, " at > '") {
			t.Errorf("main.go:%d bounds a query after the run's own second: %s", i+1, strings.TrimSpace(line))
		}
	}
	if !strings.Contains(string(src), "time.Now().UTC().Truncate(time.Second)") {
		t.Error("main.go: the run's t0 is not the whole second it started in")
	}
}
