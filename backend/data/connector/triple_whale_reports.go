package connector

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
)

// tripleWhaleExtra is a report table read the same way as the others: one row
// per shop day and keys. A summed table adds its numbers up to that grain,
// any other must already have it, or the table fails.
type tripleWhaleExtra struct {
	name, from, keys, filter     string
	text, numbers, bools, arrays string
	summed                       bool
}

func tripleWhaleExtraOf(table string) (tripleWhaleExtra, bool) {
	i := slices.IndexFunc(tripleWhaleExtras, func(e tripleWhaleExtra) bool { return e.name == table })
	if i < 0 {
		return tripleWhaleExtra{}, false
	}
	return tripleWhaleExtras[i], true
}

// tripleWhaleColumn is a field's column: a report's own currency is not the
// currency its amounts were asked in.
func tripleWhaleColumn(field string) string {
	if field == "currency" {
		return "source_currency"
	}
	return field
}

func (e tripleWhaleExtra) fields() []string {
	return strings.Fields(e.text + " " + e.numbers + " " + e.bools + " " + e.arrays)
}

func (e tripleWhaleExtra) report() tripleWhaleReport {
	selected, groups := []string{"event_date AS day"}, []string{"event_date"}
	// No key or sum alias is a source column's name, which ClickHouse would
	// read in its place.
	for _, key := range strings.Fields(e.keys) {
		text := "COALESCE(toString(" + key + "), '')"
		selected, groups = append(selected, text+" AS key_"+key), append(groups, text)
	}
	for _, field := range e.fields() {
		switch {
		case e.summed:
			selected = append(selected, "SUM("+field+") AS sum_"+field)
		case tripleWhaleColumn(field) != field:
			selected = append(selected, field+" AS "+tripleWhaleColumn(field))
		default:
			selected = append(selected, field)
		}
	}
	// No DISTINCT: identical rows of a finer grain must repeat the key too.
	query := "SELECT " + strings.Join(selected, ", ") + " FROM " + e.from + " WHERE " + tripleWhaleDateFilter + e.filter
	if e.summed {
		query += " GROUP BY " + strings.Join(groups, ", ")
	}
	return tripleWhaleReport{e.name, "", query, "SELECT day, COUNT(*) AS row_count FROM (" + query + ") AS report GROUP BY day"}
}

func (e tripleWhaleExtra) table() Table {
	t := Table{Name: e.name, PrimaryKey: append([]string{"shop_id", "day"}, strings.Fields(e.keys)...),
		Columns: []Column{{Name: "currency", Type: "string"}, {Name: "timezone", Type: "string"}}}
	for _, group := range []struct{ fields, kind string }{{e.text, "string"}, {e.numbers, "number"}, {e.bools, "boolean"}, {e.arrays, "array"}} {
		for _, field := range strings.Fields(group.fields) {
			t.Columns = append(t.Columns, Column{Name: tripleWhaleColumn(field), Type: group.kind, Nullable: true})
		}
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
	for _, group := range []struct{ fields, kind string }{{e.text, "string"}, {e.numbers, "number"}, {e.bools, "boolean"}, {e.arrays, "array"}} {
		for _, field := range strings.Fields(group.fields) {
			name, from := tripleWhaleColumn(field), tripleWhaleColumn(field)
			if e.summed {
				from = "sum_" + field
			}
			value, ok := input[from]
			if !ok {
				return "", tripleWhaleUnread(what, "missing "+name)
			}
			row[name] = nil
			if value == nil {
				continue
			}
			switch group.kind {
			case "string":
				switch value.(type) {
				case string, json.Number:
					row[name] = tripleWhaleID(value)
				default:
					ok = false
				}
			case "number":
				row[name], ok = tripleWhaleNumber(value)
			case "boolean":
				switch v := value.(type) {
				case bool:
					row[name] = v
				default:
					text := tripleWhaleID(v)
					row[name], ok = text == "1", text == "1" || text == "0"
				}
			case "array":
				row[name], ok = value.([]any)
			}
			if !ok {
				return "", tripleWhaleUnread(what, "invalid "+name)
			}
		}
	}
	encoded, _ := json.Marshal(key) // strings always encode
	return string(encoded), nil
}
