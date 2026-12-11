package forgetest

import (
	"net/http"
	"sync"
)

// after is what After runs for a pattern.
type after struct {
	mu sync.Mutex
	fn func(r *http.Request, status int)
}

func (a *after) ServeHTTP(http.ResponseWriter, *http.Request) {}

func (a *after) run(r *http.Request, status int) {
	a.mu.Lock()
	fn := a.fn
	a.mu.Unlock()
	fn(r, status)
}

// statusWriter notes the status the fake answered.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// After runs fn with the request and the status it was answered with,
// once the fake has served a request that pattern matches and outside its
// lock: fn may change the fake with its own calls. A second After for a
// pattern replaces fn.
func (f *Forgejo) After(pattern string, fn func(r *http.Request, status int)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.afters == nil {
		f.afters, f.afterOf = http.NewServeMux(), map[string]*after{}
	}
	a := f.afterOf[pattern]
	if a == nil {
		a = &after{}
		f.afterOf[pattern] = a
		f.afters.Handle(pattern, a)
	}
	a.mu.Lock()
	a.fn = fn
	a.mu.Unlock()
}
