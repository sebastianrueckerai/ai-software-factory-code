package a

import "testing"

func TestAdd(t *testing.T) {
	if err := New().Add("x"); err != nil {
		t.Fatal(err)
	}
}
