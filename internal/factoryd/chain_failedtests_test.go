package factoryd

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

// The streamed read passes every line, keeps the first jobLogLine bytes of
// a longer one, and stops at its byte limit.
func TestScanActionJobLogStreamsBoundedLines(t *testing.T) {
	long := strings.Repeat("x", 3*jobLogLine)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			t.Error("a streamed read sends no Range")
		}
		fmt.Fprint(w, "a\nb\n"+long+"\nlast")
	}))
	defer srv.Close()
	f := &Forgejo{BaseURL: srv.URL}
	var got []string
	if err := f.ScanActionJobLog(context.Background(), "tok", "o", "r", 1, 1, wholeLog, 1<<20, func(l string) { got = append(got, l) }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 || got[0] != "a\n" || got[1] != "b\n" || got[2] != long[:jobLogLine] || got[3] != "last" {
		t.Fatalf("lines %d, first %q", len(got), got[0])
	}
	got = nil
	err := f.ScanActionJobLog(context.Background(), "tok", "o", "r", 1, 1, wholeLog, 3, func(l string) { got = append(got, l) })
	if !errors.Is(err, ErrLogCut) || !reflect.DeepEqual(got, []string{"a\n"}) {
		t.Fatalf("read past the limit = %q, %v; want the whole line before it and ErrLogCut", got, err)
	}
	got = nil
	if err := f.ScanActionJobLog(context.Background(), "tok", "o", "r", 1, 1, wholeLog, int64(4+len(long)+1+4), func(l string) { got = append(got, l) }); err != nil || len(got) != 4 {
		t.Fatalf("a log of exactly the limit = %d lines, %v; want all 4 and no cut", len(got), err)
	}
}
