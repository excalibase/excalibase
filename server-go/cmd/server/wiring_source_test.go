package main

import (
	"os"
	"path/filepath"
	"strings"
)

// readWiringSource is the text of main.go and every wire_<area>.go beside it, in that order: the tests
// that pin how the server is wired read it, so moving a function between those files breaks none of them.
func readWiringSource() ([]byte, error) {
	files, err := filepath.Glob("wire_*.go")
	if err != nil {
		return nil, err
	}
	var all []byte
	for _, name := range append([]string{"main.go"}, files...) {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		body, err := os.ReadFile(name)
		if err != nil {
			return nil, err
		}
		all = append(all, body...)
		all = append(all, '\n')
	}
	return all, nil
}
