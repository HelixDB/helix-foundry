package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/helixdb/helix-foundry/backend/cmd/findings-eval/score"
)

// labelsCommand seeds the precision@5 labels from the Acme recordings: the words of each verified finding a plant
// explains are labelled useful by the generator's own truth (planted.json says what was buried and that a person
// should act on it), and the rest are listed for a person to label. Labels already in the file are kept, a person's
// first; running it again never turns a hand label over.
func labelsCommand(p paths) int {
	recs, err := score.LoadDir(filepath.Join(p.testdata, "acme"))
	if err != nil || recs["anchor"].Name == "" {
		fmt.Fprintln(os.Stderr, "labels needs the Acme recordings (scripts/findings-record.sh):", err)
		return 1
	}
	planted, err := score.LoadAcmePlanted(p.acmeEval)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	plants, err := planted.Plants()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	var labels Labels
	if raw, err := os.ReadFile(p.labels()); err == nil {
		if err := json.Unmarshal(raw, &labels); err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", p.labels(), err)
			return 1
		}
	}
	labelled := map[string]bool{}
	for _, l := range labels.Labels {
		labelled[l.Text] = true
	}
	var open []string
	for _, snap := range []string{"anchor", "anchor+7d"} {
		rep, err := recs[snap].Replay()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		byPlant, other := score.PlantTexts(plants, snap, rep)
		for _, id := range slices.Sorted(mapKeys(byPlant)) {
			for _, text := range byPlant[id] {
				if !labelled[text] {
					labelled[text] = true
					labels.Labels = append(labels.Labels, struct {
						Text   string `json:"text"`
						Useful bool   `json:"useful"`
						Source string `json:"source,omitempty"`
					}{text, true, "plant " + id})
				}
			}
		}
		for _, text := range other {
			if !labelled[text] && !slices.Contains(open, text) {
				open = append(open, text)
			}
		}
	}
	labels.ToLabel = slices.DeleteFunc(open, func(t string) bool { return labelled[t] })
	doc, err := json.MarshalIndent(labels, "", " ")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := os.WriteFile(p.labels(), append(doc, '\n'), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fromPlants := 0
	for _, l := range labels.Labels {
		if l.Source != "" {
			fromPlants++
		}
	}
	fmt.Printf("%d labels (%d from the plants), %d findings for a person to label, in %s\n", len(labels.Labels), fromPlants, len(labels.ToLabel), p.labels())
	return 0
}

func mapKeys[K comparable, V any](m map[K]V) func(func(K) bool) {
	return func(yield func(K) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}
