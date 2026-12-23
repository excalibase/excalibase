package helpbot

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

// DefaultDocsPath is where the image build puts the docs the bot answers from
// (cmd/helpdocs). They hold nothing about any project or account.
const DefaultDocsPath = "/usr/share/excalibase/help-docs.json"

// Section is one piece of a published docs page.
type Section struct {
	Title   string `json:"title"`
	Heading string `json:"heading"`
	URL     string `json:"url"`
	Text    string `json:"text"`
}

// loadIndex refuses an empty set: a bot with no docs would answer nothing and look healthy.
func loadIndex(path string) (*index, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the docs: %w", err)
	}
	var sections []Section
	if err := json.Unmarshal(raw, &sections); err != nil {
		return nil, fmt.Errorf("read the docs in %s: %w", path, err)
	}
	if len(sections) == 0 {
		return nil, errors.New("no docs sections in " + path)
	}
	return newIndex(sections), nil
}
