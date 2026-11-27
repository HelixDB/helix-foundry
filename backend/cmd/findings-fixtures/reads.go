package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/helixdb/helix-foundry/backend/findings"
)

// huntFile is testdata/mock/hunt.json: the mock's goals, the customers its
// leads are made for and the removal its decision's verified flip rests on.
type huntFile struct {
	Hunt struct {
		Criteria json.RawMessage `json:"criteria"`
	} `json:"hunt"`
	Subjects []struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	} `json:"subjects"`
	Decision struct {
		Removal struct {
			Link    string `json:"link"`
			Subject struct{ Type, ID string }
			Object  struct{ Type, ID string }
		} `json:"removal"`
		Pred string `json:"pred"`
	} `json:"decision"`
}

// reads writes the reads the mock's hunt and decision need answered besides
// the measures: each lead subject's criteria reads, and the impact read of the
// decision's removal flip. scripts/findings-answers.ts answers them.
func reads() ([]byte, error) {
	root, err := repoRoot()
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(filepath.Join(root, "backend", "findings", "testdata", "mock", "hunt.json"))
	if err != nil {
		return nil, err
	}
	var hunt huntFile
	if err := json.Unmarshal(raw, &hunt); err != nil {
		return nil, fmt.Errorf("hunt.json: %w", err)
	}
	criteria, err := findings.ParseCriteria(hunt.Hunt.Criteria)
	if err != nil {
		return nil, fmt.Errorf("the hunt's criteria: %w", err)
	}
	type item struct {
		ID   string          `json:"id"`
		Read json.RawMessage `json:"read"`
	}
	var out []item
	for _, s := range hunt.Subjects {
		subject, err := criteria.SubjectReads(s.ID)
		if err != nil {
			return nil, err
		}
		for _, r := range subject {
			out = append(out, item{ID: s.ID + "/" + string(r.ID), Read: r.Read})
		}
	}
	rm := hunt.Decision.Removal
	impact, err := findings.ImpactRead(findings.RemoveFact{
		Link:    rm.Link,
		Subject: findings.EntityRef{Type: rm.Subject.Type, ID: rm.Subject.ID},
		Object:  findings.EntityRef{Type: rm.Object.Type, ID: rm.Object.ID},
	}, hunt.Decision.Pred)
	if err != nil {
		return nil, err
	}
	out = append(out, item{ID: "decision/impact", Read: impact})
	body, err := json.Marshal(map[string]any{
		"about": "The reads the mock's hunt and decision need answered besides the measures (go run ./cmd/findings-fixtures reads): each lead subject's criteria reads and the impact read of the decision's removal flip. pnpm tsx scripts/findings-answers.ts answers them.",
		"reads": out,
	})
	if err != nil {
		return nil, err
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, body, "", " "); err != nil {
		return nil, err
	}
	pretty.WriteByte('\n')
	return pretty.Bytes(), nil
}
