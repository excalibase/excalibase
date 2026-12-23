// Command helpdocs writes the help assistant's copy of the published docs. The
// image build runs it and stops when the docs cannot be read in full.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/excalibase/provisioning-poc/internal/helpdocs"
)

const (
	attempts    = 3
	minPages    = 30
	minSections = 100
)

func main() {
	site := flag.String("site", "https://excalibase.io", "the docs site")
	out := flag.String("out", "help-docs.json", "the file to write")
	flag.Parse()
	client := &http.Client{Timeout: 30 * time.Second}
	for attempt := 1; ; attempt++ {
		sections, err := helpdocs.Fetch(context.Background(), client, helpdocs.Site{URL: *site, MinPages: minPages})
		if err == nil && len(sections) >= minSections {
			write(*out, sections)
			log.Printf("wrote %d docs sections to %s", len(sections), *out)
			return
		}
		if attempt == attempts {
			log.Fatalf("the docs could not be read from %s: %d sections, %v", *site, len(sections), err)
		}
		time.Sleep(time.Duration(attempt) * 5 * time.Second)
	}
}

func write(path string, sections any) {
	raw, err := json.Marshal(sections)
	if err != nil {
		log.Fatal(err)
	}
	// The server runs as another user, so the file is readable by all; it is public text.
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		log.Fatal(err)
	}
}
