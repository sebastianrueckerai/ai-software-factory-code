package bump

import "github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"

// Result is what a bump hands back from its pod: the files it changed, by
// path, and its report.
type Result struct {
	Files  map[string]string `json:"files"`
	Report Report            `json:"report"`
}

// Encode is r as the pod prints it last (textutil.EncodeResult).
func (r Result) Encode() (string, error) { return textutil.EncodeResult("upstream-bump", r) }

// DecodeResult reads the result a pod's log ends with.
func DecodeResult(log string) (Result, error) {
	var r Result
	return r, textutil.DecodeResult(log, "upstream-bump", &r)
}
