package score

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
)

// Draft is a goal text of tests/findings/vc/drafts.json with the set of companies the person means by it.
type Draft struct {
	ID     string   `json:"id"`
	Text   string   `json:"text"`
	Answer []string `json:"answer"`
}

// LoadDrafts reads drafts.json.
func LoadDrafts(path string) ([]Draft, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Drafts []Draft `json:"drafts"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return doc.Drafts, nil
}

// SetScore is how much of the intended set a drafted hunt finds (recall) and how much of what it finds is intended
// (precision). An empty set is found completely and is never wrong: a draft that finds nothing where nothing is
// meant is right.
func SetScore(got, want []string) (recall, precision float64) {
	hit := 0
	for _, d := range got {
		if slices.Contains(want, d) {
			hit++
		}
	}
	recall, precision = 1, 1
	if len(want) > 0 {
		recall = float64(hit) / float64(len(want))
	}
	if len(got) > 0 {
		precision = float64(hit) / float64(len(got))
	}
	return recall, precision
}
