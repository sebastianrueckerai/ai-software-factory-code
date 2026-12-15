package textutil_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

func TestEUR(t *testing.T) {
	for _, tc := range []struct {
		v    float64
		want string
	}{
		{0, "0.00"},
		{0.6, "0.60"},
		{2.675, "2.67"},
		{0.0005, "less than 0.01"},
		{0.0049, "less than 0.01"},
		{0.0099, "0.01"},
		{10 - 9.99, "0.01"},
		{0.01, "0.01"},
		{12, "12.00"},
		{-1.5, "-1.50"},
	} {
		if got := textutil.EUR(tc.v); got != tc.want {
			t.Errorf("textutil.EUR(%v) = %q, want %q", tc.v, got, tc.want)
		}
	}
}
