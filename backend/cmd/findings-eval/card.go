package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/helixdb/helix-foundry/backend/findings"
)

// A Card is what a person sees on a finding's page (plan §8, the finding page): its sentence with every value tied to the
// read it comes from, and for a decision the action, the options and the tradeoff, labelled as the model's judgement, and
// what would flip it. The judge of the card row is shown this and nothing the page does not show.
type Card struct {
	Sentence string       `json:"sentence"`
	Kind     string       `json:"kind"`
	Family   string       `json:"family"`
	Numbers  []string     `json:"numbers,omitempty"`
	Action   string       `json:"action,omitempty"`
	Options  []CardOption `json:"options,omitempty"`
	Tradeoff string       `json:"tradeoff,omitempty"`
	Flips    []string     `json:"flips,omitempty"`
}

// CardOption is an option as the page shows it.
type CardOption struct {
	Label     string `json:"label"`
	Cost      string `json:"cost,omitempty"`
	DoNothing bool   `json:"do_nothing,omitempty"`
}

// cardOf is the card of a sentence's segments and the finding's body.
func cardOf(segs []findings.Segment, kind, family string, body findings.Body) Card {
	c := Card{Kind: kind, Family: family}
	var b strings.Builder
	for _, s := range segs {
		switch s := s.(type) {
		case findings.Text:
			b.WriteString(s.S)
		case findings.SegmentValue:
			b.WriteString(s.Display)
			if s.E != "" {
				c.Numbers = append(c.Numbers, fmt.Sprintf("%s = %s (read %s, %s)", s.Slot, s.Display, s.E, s.Pointer))
			}
		}
	}
	c.Sentence = b.String()
	d, ok := body.(findings.Decision)
	if !ok {
		return c
	}
	c.Action = string(d.Action.Kind)
	for i, t := range d.Action.Targets {
		if i == 0 {
			c.Action += " "
		} else {
			c.Action += ", "
		}
		c.Action += t.String()
	}
	for _, o := range d.Options {
		c.Options = append(c.Options, CardOption{Label: o.Label, Cost: o.Cost, DoNothing: o.DoNothing})
	}
	c.Tradeoff = d.Tradeoff
	for _, f := range d.Flips {
		switch f := f.(type) {
		case findings.ThresholdFlip:
			c.Flips = append(c.Flips, fmt.Sprintf("the margin of claim %s changing sign", f.Claim))
		case findings.RemovalFlip:
			switch r := f.Change.(type) {
			case findings.UnsetProp:
				c.Flips = append(c.Flips, fmt.Sprintf("unsetting %s of %s ends %s (the engine confirmed it)", r.Prop, r.Entity, f.Pred))
			case findings.RemoveFact:
				c.Flips = append(c.Flips, fmt.Sprintf("removing the %s link from %s to %s ends %s (the engine confirmed it)", r.Link, r.Subject, r.Object, f.Pred))
			}
		}
	}
	return c
}

// Text is the card as the judge is shown it.
func (c Card) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Sentence: %s\nKind: %s, family %s\n", c.Sentence, c.Kind, c.Family)
	if len(c.Numbers) > 0 {
		b.WriteString("Numbers in the sentence, each tied to the recorded read it comes from:\n")
		for _, n := range c.Numbers {
			b.WriteString("- " + n + "\n")
		}
	}
	if c.Action != "" {
		b.WriteString("Action proposed: " + c.Action + "\n")
	}
	if len(c.Options) > 0 {
		b.WriteString("Options (the model's judgement, not proven):\n")
		for _, o := range c.Options {
			switch {
			case o.DoNothing:
				b.WriteString("- Do nothing\n")
			case o.Cost != "":
				fmt.Fprintf(&b, "- %s (cost: %s)\n", o.Label, o.Cost)
			default:
				b.WriteString("- " + o.Label + "\n")
			}
		}
	}
	if c.Tradeoff != "" {
		b.WriteString("Tradeoff (the model's judgement, not proven): " + c.Tradeoff + "\n")
	}
	if len(c.Flips) > 0 {
		b.WriteString("What would flip it:\n")
		for _, f := range c.Flips {
			b.WriteString("- " + f + "\n")
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// cardsFromDump are the cards of the agent findings of a recorder dump's findings.jsonl, in the file's order: the
// findings a live run published, as the page shows them (text_json's segments, body_json's decision).
func cardsFromDump(path string) ([]Card, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var cards []Card
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	for sc.Scan() {
		var row struct {
			Kind     string          `json:"kind"`
			Family   string          `json:"family"`
			Origin   string          `json:"origin"`
			BodyJSON json.RawMessage `json:"body_json"`
			TextJSON json.RawMessage `json:"text_json"`
		}
		if err := json.Unmarshal(sc.Bytes(), &row); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if row.Origin != "agent" {
			continue
		}
		var segs []struct {
			Text     string `json:"text"`
			Slot     string `json:"slot"`
			Value    string `json:"value"`
			Pointer  string `json:"pointer"`
			Evidence string `json:"evidence"`
		}
		if err := json.Unmarshal(row.TextJSON, &segs); err != nil {
			return nil, fmt.Errorf("%s: text: %w", path, err)
		}
		var parts []findings.Segment
		for _, s := range segs {
			if s.Slot == "" {
				parts = append(parts, findings.Text{S: s.Text})
				continue
			}
			parts = append(parts, findings.SegmentValue{Display: s.Value, Slot: s.Slot, E: findings.EvidenceID(s.Evidence), Pointer: s.Pointer})
		}
		body, err := findings.ParseBody(row.BodyJSON)
		if err != nil {
			return nil, fmt.Errorf("%s: body: %w", path, err)
		}
		cards = append(cards, cardOf(parts, row.Kind, row.Family, body))
	}
	return cards, sc.Err()
}
