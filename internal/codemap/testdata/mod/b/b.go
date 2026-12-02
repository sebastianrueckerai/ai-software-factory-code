package b

import "fmt"

// Full reports a full store.
func Full(v string) error { return fmt.Errorf("full: %s", v) }

type Closer struct{}

func (Closer) Close() error { return nil }
