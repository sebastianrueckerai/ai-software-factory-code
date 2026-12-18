// Command deep runs the fuzz tests of the module in the current directory
// for an equal share of DEEP_FUZZ_SECONDS (default 480, at least 10 seconds
// each) and prints one SARIF 2.1.0 document: a result for each crash. When
// not every test gets 10 seconds, each week runs the next tests in turn. It
// is the work of `bash check deep`. It exits non-zero when the packages
// cannot be listed, and after it printed the document when a fuzz test
// could not be built or run.
package main

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

func main() {
	total := 480
	if v := os.Getenv("DEEP_FUZZ_SECONDS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			fmt.Fprintf(os.Stderr, "deep: DEEP_FUZZ_SECONDS is %q, want a number of seconds\n", v)
			os.Exit(1)
		}
		total = n
	}
	week := int(time.Now().Unix() / int64(7*24*time.Hour/time.Second))
	doc, err := run(".", total, week, os.Stderr)
	if doc != nil {
		fmt.Printf("%s\n", doc)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "deep:", err)
		os.Exit(1)
	}
}
