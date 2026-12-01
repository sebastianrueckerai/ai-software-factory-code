package main

import (
	"os"

	"example.test/mod/a"
	"example.test/mod/b"
)

func main() {
	s := a.New()
	if err := s.Add("x"); err != nil {
		os.Exit(1)
	}
	var c b.Closer
	c.Close()
	f, _ := os.Open("x")
	f.Close()
}
