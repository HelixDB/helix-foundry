package connector

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"time"
)

// tripleWhaleExtra is a report table read the same way as the others: one row
// per shop day and keys. Triple Whale's functions (_tvf) give other rows when
// other columns are asked for, so every query groups to that grain itself:
// its numbers are summed and its texts are the group's highest. assets are
// the asset types to ask for one by one.
type tripleWhaleExtra struct {
	name, from, keys, filter string
	text, numbers, assets    string
}

// tripleWhaleExtrasEvery spaces these tables' full reads: each asks for the
// whole history again, which ends yesterday, and together they may take half
// of a sync and most of a user's 100 queries a minute.
const tripleWhaleExtrasEvery = 6 * time.Hour

func tripleWhaleExtraOf(table string) (tripleWhaleExtra, bool) {
	i := slices.IndexFunc(tripleWhaleExtras, func(e tripleWhaleExtra) bool { return e.name == table })
	if i < 0 {
		return tripleWhaleExtra{}, false
	}
	return tripleWhaleExtras[i], true
}

// FullReadEvery spaces the extra tables' full reads; the others are read, or
// followed, at every sync.
func (*tripleWhaleKind) FullReadEvery(table string) time.Duration {
	if _, extra := tripleWhaleExtraOf(table); extra {
		return tripleWhaleExtrasEvery
	}
	return 0
}

// reports are the table's queries: one, or one for each asset type.
func (e tripleWhaleExtra) reports() []tripleWhaleReport {
	if e.assets == "" {
		return []tripleWhaleReport{e.report("")}
	}
	var reports []tripleWhaleReport
	for _, asset := range strings.Fields(e.assets) {
		reports = append(reports, e.report(" AND asset_type = '"+asset+"'"))
	}
	return reports
}

func (e tripleWhaleExtra) report(asset string) tripleWhaleReport {
	selected, groups := []string{"event_date AS day"}, []string{"event_date"}
	// No alias is a source column's name, which ClickHouse would read in its
	// place.
	for _, key := range strings.Fields(e.keys) {
		text := "COALESCE(toString(" + key + "), '')"
		selected, groups = append(selected, text+" AS key_"+key), append(groups, text)
	}
	for _, field := range strings.Fields(e.text) {
		selected = append(selected, "MAX("+field+") AS max_"+field)
	}
	for _, field := range strings.Fields(e.numbers) {
		selected = append(selected, "SUM("+field+") AS sum_"+field)
	}
	query := "SELECT " + strings.Join(selected, ", ") + " FROM " + e.from + " WHERE " + tripleWhaleDateFilter + e.filter + asset +
		" GROUP BY " + strings.Join(groups, ", ")
	return tripleWhaleReport{e.name, "", query, "SELECT day, COUNT(*) AS row_count FROM (" + query + ") AS report GROUP BY day", leftOutNothing}
}

func (e tripleWhaleExtra) table() Table {
	t := Table{Name: e.name, PrimaryKey: append([]string{"shop_id", "day"}, strings.Fields(e.keys)...),
		Columns: []Column{{Name: "currency", Type: "string"}, {Name: "timezone", Type: "string"}}}
	for _, field := range strings.Fields(e.text) {
		t.Columns = append(t.Columns, Column{Name: field, Type: "string", Nullable: true})
	}
	for _, field := range strings.Fields(e.numbers) {
		t.Columns = append(t.Columns, Column{Name: field, Type: "number", Nullable: true})
	}
	return t
}

// row adds a reply row's keys and values to row and returns the row's key.
func (e tripleWhaleExtra) row(what string, input, row map[string]any) (string, error) {
	key := []any{row["day"]}
	for _, name := range strings.Fields(e.keys) {
		value, ok := input["key_"+name].(string)
		if !ok {
			return "", tripleWhaleUnread(what, "missing or invalid "+name)
		}
		row[name] = cmp.Or(value, tripleWhaleNone)
		key = append(key, row[name])
	}
	for _, name := range strings.Fields(e.text) {
		switch value := input["max_"+name].(type) {
		case string, json.Number:
			row[name] = tripleWhaleID(value)
		case nil:
			if _, sent := input["max_"+name]; !sent {
				return "", tripleWhaleUnread(what, "missing "+name)
			}
			row[name] = nil
		default:
			return "", tripleWhaleUnread(what, "invalid "+name)
		}
	}
	for _, name := range strings.Fields(e.numbers) {
		value, sent := input["sum_"+name]
		if !sent {
			return "", tripleWhaleUnread(what, "missing "+name)
		}
		row[name] = nil
		if value == nil {
			continue
		}
		number, ok := tripleWhaleNumber(value)
		if !ok {
			return "", tripleWhaleUnread(what, "invalid "+name)
		}
		row[name] = number
	}
	encoded, _ := json.Marshal(key) // strings always encode
	return string(encoded), nil
}
