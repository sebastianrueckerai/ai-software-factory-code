package factoryd

import (
	"io"
	"net/http"
	"strconv"
	"strings"
)

// firstPage serves h for a paged list's first page and an empty page
// after it, for stubs that answer a list whatever the page asked.
func firstPage(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if p := r.URL.Query().Get("page"); p != "" && p != "1" && !strings.Contains(r.URL.Path, "/git/trees/") && !strings.HasSuffix(r.URL.Path, "/actions/tasks") {
			io.WriteString(w, `[]`)
			return
		}
		h(w, r)
	}
}

// servePage answers a paged list the way a Forgejo with a smaller
// MAX_RESPONSE_ITEMS does: per items a page whatever the limit asked,
// then an empty page.
func servePage(w http.ResponseWriter, r *http.Request, per int, items ...string) {
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	lo := min(max(page-1, 0)*per, len(items))
	io.WriteString(w, "["+strings.Join(items[lo:min(lo+per, len(items))], ",")+"]")
}
