package main

import (
	"flag"
	"fmt"
	"os"
)

func main() {
	path := flag.String("file", "CHANGELOG.md", "path to the changelog to validate")
	flag.Parse()

	if err := checkFile(*path); err != nil {
		fmt.Fprintln(os.Stderr, "check-changelog:", err)
		os.Exit(1)
	}
	fmt.Printf("check-changelog: %s is valid\n", *path)
}
