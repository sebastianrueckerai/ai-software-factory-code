// Package sample_test is the fixed target of the check script's own tests under proofs/.
package sample_test

import "testing"

func TestSampleWithSubtests(t *testing.T) {
	t.Run("one", func(t *testing.T) {})
	t.Run("two", func(t *testing.T) {})
}

func TestSamplePlainA(t *testing.T) {}

func TestSamplePlainB(t *testing.T) {}
