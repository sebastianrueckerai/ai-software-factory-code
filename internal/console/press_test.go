package console

import (
	"net/http"
	"net/http/httptest"
)

// pressRefreshes reports whether rec answers an htmx press as it should:
// no content and the board-refresh trigger.
func pressRefreshes(rec *httptest.ResponseRecorder) bool {
	return rec.Code == http.StatusNoContent && rec.Body.Len() == 0 && rec.Header().Get("HX-Trigger") == "board-refresh"
}
