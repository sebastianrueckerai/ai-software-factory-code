package objectstest

import "net/http"

// OneShotClient is Client with a connection per request: a test inside a
// synctest bubble ends with no idle keep-alive connection left behind.
func (s *Store) OneShotClient() *http.Client {
	c := s.Client()
	c.Transport.(*http.Transport).DisableKeepAlives = true
	return c
}
