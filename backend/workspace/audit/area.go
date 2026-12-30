// Package audit is the workspace audit log's vocabulary: its closed sets
// (actions, areas, resource types, actor kinds, sources and system
// workers), each with the key it is stored and sent by; the sealed Actor;
// the Event a change records and its limits; the Pending event a call
// stages inside its change's transaction; and the Query a page of the log
// is read with. It imports neither the API's protos nor the store: both map
// onto it by key.
//
// A key is stored for the retention period and outlives the release that
// wrote it, so keys are only ever added: never renamed or reused
// (testdata/actions.json pins the actions'). A key this release doesn't know
// parses as the set's Unspecified.
package audit

import (
	"slices"
	"strings"
)

// Area is the part of Foundry an action belongs to; each action has exactly
// one. Its key is its lower-case name.
type Area uint8

// The areas. AreaUnspecified is no area: a key this release doesn't know.
const (
	AreaUnspecified Area = iota
	AreaWorkspace
	AreaBilling
	AreaConnectors
	AreaDocuments
	AreaOntology
	AreaReviews
	AreaAnalyst
	AreaFounder
	AreaDashboards
	AreaAutomations
	AreaWorkflows
	AreaAccess
	AreaSlack
	AreaSettings
	AreaAudit
	AreaGmail
	areaCount
)

var areaKeys = [...]string{
	AreaUnspecified: "",
	AreaWorkspace:   "workspace",
	AreaBilling:     "billing",
	AreaConnectors:  "connectors",
	AreaDocuments:   "documents",
	AreaOntology:    "ontology",
	AreaReviews:     "reviews",
	AreaAnalyst:     "analyst",
	AreaFounder:     "founder",
	AreaDashboards:  "dashboards",
	AreaAutomations: "automations",
	AreaWorkflows:   "workflows",
	AreaAccess:      "access",
	AreaSlack:       "slack",
	AreaSettings:    "settings",
	AreaAudit:       "audit",
	AreaGmail:       "gmail",
}

// Every area has a key: the table is as long as the set.
var _ = [1]struct{}{}[len(areaKeys)-int(areaCount)]

// Key is the area's stored key; "" for AreaUnspecified or a value outside
// the set.
func (a Area) Key() string { return keyOf(areaKeys[:], a) }

// Valid reports whether a is one of the set's areas.
func (a Area) Valid() bool { return a > AreaUnspecified && a < areaCount }

// ParseArea is the area key names; AreaUnspecified for a key this release
// doesn't know.
func ParseArea(key string) Area { return parseKey[Area](areaKeys[:], key) }

// Areas is every area, in order.
func Areas() []Area { return members[Area](areaCount) }

// keyOf is v's key in keys; "" outside it.
func keyOf[T ~uint8 | ~uint16](keys []string, v T) string {
	if int(v) >= len(keys) {
		return ""
	}
	return keys[v]
}

// parseKey is the value whose key is key; the zero value (each set's
// Unspecified) when none is, or key is empty.
func parseKey[T ~uint8 | ~uint16](keys []string, key string) T {
	if key == "" {
		return 0
	}
	for i, k := range keys {
		if k == key {
			return T(i)
		}
	}
	return 0
}

// matchKeys is every value whose key, with spaces for its underscores,
// contains text, ignoring case; none for blank text.
func matchKeys[T any](values []T, key func(T) string, text string) []T {
	text = strings.ToLower(strings.TrimSpace(text))
	if text == "" {
		return nil
	}
	var out []T
	for _, v := range values {
		k := key(v)
		if strings.Contains(k, text) || strings.Contains(strings.ReplaceAll(k, "_", " "), text) {
			out = append(out, v)
		}
	}
	return out
}

// apostrophes folds the apostrophes text may be typed with into the one
// labels use, so a label matches whichever a keyboard sent.
var apostrophes = strings.NewReplacer("'", "’", "‘", "’", "ʼ", "’")

// matchLabels is every value whose key (as matchKeys matches it) or label
// contains text, ignoring case and apostrophes' form. None for blank text.
func matchLabels[T comparable](values []T, key, label func(T) string, text string) []T {
	byKey := matchKeys(values, key, text)
	text = apostrophes.Replace(strings.ToLower(strings.TrimSpace(text)))
	if text == "" {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(values), func(v T) bool {
		return !slices.Contains(byKey, v) && !strings.Contains(apostrophes.Replace(strings.ToLower(label(v))), text)
	})
}

// members is every value of a set from 1 (the value after Unspecified) to
// count, exclusive.
func members[T ~uint8 | ~uint16](count T) []T {
	out := make([]T, 0, int(count)-1)
	for v := T(1); v < count; v++ {
		out = append(out, v)
	}
	return out
}
