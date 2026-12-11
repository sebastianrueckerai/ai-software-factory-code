package factoryd

import (
	"bytes"
	"compress/gzip"
	"testing"
)

func wrap(cases string) string {
	return `<testsuites><testsuite name="p">` + cases + `</testsuite></testsuites>`
}

func gzipped(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
