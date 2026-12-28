package textutil

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// maxResult bounds a result's JSON: the update's ten files are about 80 KB,
// the agent context map and the card flow about 1.2 MB.
const maxResult = 8 << 20

// EncodeResult is v as a pod prints it last for factoryd: base64 of its
// gzipped JSON in lines of 76 between the marker lines "<name>: result"
// and "<name>: end".
func EncodeResult(name string, v any) (string, error) {
	var z bytes.Buffer
	w := gzip.NewWriter(&z)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		return "", err
	}
	if err := w.Close(); err != nil {
		return "", err
	}
	s := base64.StdEncoding.EncodeToString(z.Bytes())
	var b strings.Builder
	b.WriteString(name + ": result\n")
	for len(s) > 76 {
		b.WriteString(s[:76] + "\n")
		s = s[76:]
	}
	b.WriteString(s + "\n" + name + ": end\n")
	return b.String(), nil
}

// DecodeResult reads into v the result of name a pod's log ends with.
func DecodeResult(log, name string, v any) error {
	_, rest, ok := strings.Cut(log, name+": result\n")
	body, _, done := strings.Cut(rest, name+": end\n")
	if !ok || !done {
		return errors.New("the log holds no result between its marker lines")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(body, "\n", ""))
	if err != nil {
		return fmt.Errorf("the result: %w", err)
	}
	z, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("the result: %w", err)
	}
	if err := json.NewDecoder(io.LimitReader(z, maxResult)).Decode(v); err != nil {
		return fmt.Errorf("the result: %w", err)
	}
	return nil
}
