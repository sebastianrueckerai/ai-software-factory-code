package factoryd

import (
	"context"
	"sync"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
)

type fakeObjectStore struct {
	mu   sync.Mutex
	puts []struct {
		key  string
		body []byte
	}
}

func (s *fakeObjectStore) Put(ctx context.Context, key string, body []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.puts = append(s.puts, struct {
		key  string
		body []byte
	}{key, body})
	return nil
}

// Get returns the last body put under key, nil when none was.
func (s *fakeObjectStore) Get(ctx context.Context, key string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.puts) - 1; i >= 0; i-- {
		if s.puts[i].key == key {
			return s.puts[i].body, nil
		}
	}
	return nil, nil
}

// Delete forgets every body put under key.
func (s *fakeObjectStore) Delete(_ context.Context, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.puts {
		if s.puts[i].key == key {
			s.puts[i].body = nil
		}
	}
	return nil
}

var _ objects.ObjectStore = (*fakeObjectStore)(nil)
