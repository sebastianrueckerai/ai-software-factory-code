// Package a holds the store.
package a

import "example.test/mod/b"

// Store keeps items.
// It is not safe for concurrent use.
type Store struct{ items []string }

const (
	Max = 3
	min = 1
)

// Add puts v in the store.
func (s *Store) Add(v string) error {
	if len(s.items) >= Max {
		return b.Full(v)
	}
	s.items = append(s.items, v)
	return s.check()
}

func (s *Store) check() error { return nil }

// New makes a store.
func New() *Store { return &Store{} }
