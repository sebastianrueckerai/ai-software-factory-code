// Command deep runs every fuzz test of the module in the current directory
// for an equal share of DEEP_FUZZ_SECONDS (default 480, at least 10 seconds
// each) and prints one SARIF 2.1.0 document: a result for each crash. It is
// the work of `bash check deep`. It exits non-zero only when a fuzz test
// cannot be built or run.
package main

import (
	"fmt"
	"os"
	"strconv"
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
	doc, err := run(".", total, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "deep:", err)
		os.Exit(1)
	}
	fmt.Printf("%s\n", doc)
}
