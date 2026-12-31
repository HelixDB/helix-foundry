package connector

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"
)

// A Unity Catalog metric view defines measures once, for every tool: a
// source, dimensions to group by, and measures as aggregate expressions.
// It holds no rows to read. A measure has a value only at the grain a query
// asks for (MEASURE(...) GROUP BY ...), and values of one grain don't add up
// to another's: two days' distinct users aren't the sum of each day's. So
// this kind reads what the metric views say, never what they evaluate to,
// as three tables beside the connection's own. A customer who wants values
// synced makes a standard view at a fixed grain, which is read as any view.
//
// Each definition is its view's DESCRIBE TABLE EXTENDED … AS JSON, which
// needs SELECT on the view alone: information_schema.views gives the text to
// the view's owner only.

// The metadata tables of a connection that sees any metric view. A Unity
// Catalog table is named CATALOG.SCHEMA.TABLE, so none is named as these.
const (
	databricksMetricViewsTable = "metric_views"
	databricksMeasuresTable    = "metric_view_measures"
	databricksDimensionsTable  = "metric_view_dimensions"
)

// databricksMetricTables are those tables, as Discover lists them. Nested
// parts of a definition (joins, a format, a window) are JSON text.
var databricksMetricTables = []Table{
	{Name: databricksMetricViewsTable, PrimaryKey: []string{"name"}, Columns: []Column{
		{Name: "name", Type: "STRING"}, {Name: "comment", Type: "STRING", Nullable: true}, {Name: "owner", Type: "STRING", Nullable: true},
		{Name: "source", Type: "STRING", Nullable: true}, {Name: "filter", Type: "STRING", Nullable: true}, {Name: "joins", Type: "STRING", Nullable: true},
		{Name: "yaml_version", Type: "STRING", Nullable: true}, {Name: "definition", Type: "STRING", Nullable: true},
		{Name: "last_altered", Type: "TIMESTAMP", Nullable: true}, {Name: "last_altered_by", Type: "STRING", Nullable: true},
		// Why the definition is missing or partly read; null when it is whole.
		{Name: "problem", Type: "STRING", Nullable: true},
	}},
	{Name: databricksMeasuresTable, PrimaryKey: []string{"metric_view", "name"}, Columns: []Column{
		{Name: "metric_view", Type: "STRING"}, {Name: "name", Type: "STRING"}, {Name: "expression", Type: "STRING", Nullable: true},
		{Name: "description", Type: "STRING", Nullable: true}, {Name: "display_name", Type: "STRING", Nullable: true},
		{Name: "synonyms", Type: "STRING", Nullable: true}, {Name: "data_type", Type: "STRING", Nullable: true},
		{Name: "format", Type: "STRING", Nullable: true}, {Name: "window", Type: "STRING", Nullable: true}, {Name: "partition", Type: "STRING", Nullable: true},
	}, ForeignKeys: []ForeignKey{{Column: "metric_view", ReferencedTable: databricksMetricViewsTable, ReferencedColumn: "name"}}},
	{Name: databricksDimensionsTable, PrimaryKey: []string{"metric_view", "name"}, Columns: []Column{
		{Name: "metric_view", Type: "STRING"}, {Name: "name", Type: "STRING"}, {Name: "expression", Type: "STRING", Nullable: true},
		{Name: "description", Type: "STRING", Nullable: true}, {Name: "display_name", Type: "STRING", Nullable: true},
		{Name: "synonyms", Type: "STRING", Nullable: true}, {Name: "data_type", Type: "STRING", Nullable: true},
		{Name: "format", Type: "STRING", Nullable: true},
	}, ForeignKeys: []ForeignKey{{Column: "metric_view", ReferencedTable: databricksMetricViewsTable, ReferencedColumn: "name"}}},
}

// databricksMetricTable reports whether name is one of databricksMetricTables.
func databricksMetricTable(name string) bool {
	return slices.ContainsFunc(databricksMetricTables, func(t Table) bool { return t.Name == name })
}

const (
	// databricksMaxMetricViews bounds the definitions one sync reads, each a
	// statement of its own; a view past it is listed with the reason.
	databricksMaxMetricViews = 200
	// databricksMaxDefinition is the largest definition, in bytes, that is
	// parsed: one is a page or two of YAML.
	databricksMaxDefinition = 1 << 20
	// databricksMetricsTTL is how long one sync's definitions serve its
	// three tables, so each statement runs once.
	databricksMetricsTTL = 15 * time.Minute
)

// databricksMetricView is a metric view as information_schema lists it and,
// once described, its definition.
type databricksMetricView struct {
	name, owner, comment, alteredBy string
	altered                         any // RFC 3339 text, or nil

	definition string
	spec       databricksMetricSpec
	columns    []databricksDescribedColumn
	problem    string
}

// databricksMetricSpec is the YAML of a metric view's definition, versions
// 0.1 and 1.1. A key it doesn't name stays readable in the definition.
type databricksMetricSpec struct {
	Version string           `yaml:"version"`
	Comment string           `yaml:"comment"`
	Source  string           `yaml:"source"`
	Filter  string           `yaml:"filter"`
	Joins   databricksNested `yaml:"joins"`
	// Fields is what later versions call Dimensions; both are accepted.
	Fields     []databricksMetricField `yaml:"fields"`
	Dimensions []databricksMetricField `yaml:"dimensions"`
	Measures   []databricksMetricField `yaml:"measures"`
}

type databricksMetricField struct {
	Name        string           `yaml:"name"`
	Expr        string           `yaml:"expr"`
	Comment     string           `yaml:"comment"`
	DisplayName string           `yaml:"display_name"`
	Synonyms    []string         `yaml:"synonyms"`
	Format      databricksNested `yaml:"format"`
	Window      databricksNested `yaml:"window"`
	Partition   databricksNested `yaml:"partition"`
}

// defines reports whether f is the field of column name. Databricks names one
// without a name of its own by its expression, spaces aside, or, for a
// column's path (source.status), by the column.
func (f databricksMetricField) defines(name string) bool {
	if f.Name != "" {
		return strings.EqualFold(f.Name, name)
	}
	expr := strings.Join(strings.Fields(f.Expr), "")
	return expr != "" && (strings.EqualFold(expr, strings.Join(strings.Fields(name), "")) ||
		strings.EqualFold(strings.Trim(expr[strings.LastIndex(expr, ".")+1:], "`"), name))
}

// databricksNested is a nested part of a definition as JSON text, empty when
// the definition has none.
type databricksNested string

// UnmarshalYAML reads the part whatever its shape; one JSON can't say (a map
// keyed by a list, say) is a definition that doesn't read.
func (n *databricksNested) UnmarshalYAML(node *yaml.Node) error {
	var part any
	if err := node.Decode(&part); err != nil {
		return err
	}
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false) // a join's condition reads as it was written
	if err := enc.Encode(part); err != nil {
		return err
	}
	*n = databricksNested(strings.TrimSpace(b.String()))
	return nil
}

// databricksDescribedColumn is a column of DESCRIBE … AS JSON. Its type is
// an object: {"name":"decimal","precision":12,"scale":2}.
type databricksDescribedColumn struct {
	Name string `json:"name"`
	Type struct {
		Name      string `json:"name"`
		Precision *int   `json:"precision"`
		Scale     *int   `json:"scale"`
	} `json:"type"`
	Comment   string `json:"comment"`
	IsMeasure bool   `json:"is_measure"`
}

// dataType is the column's type as information_schema names one.
func (c databricksDescribedColumn) dataType() string {
	name := strings.ToUpper(c.Type.Name)
	if c.Type.Precision != nil && c.Type.Scale != nil {
		return fmt.Sprintf("%s(%d,%d)", name, *c.Type.Precision, *c.Type.Scale)
	}
	return name
}

// metricViews lists the metric views of the catalogs and schemas read that
// the principal may see, by name.
func (c *databricksClient) metricViews(ctx context.Context) ([]*databricksMetricView, error) {
	var views []*databricksMetricView
	for _, catalog := range c.settings.Catalogs {
		scope, params := c.settings.scope(catalog)
		if err := c.query(ctx, `SELECT c.table_schema, c.table_name, c.table_owner, c.comment, unix_micros(c.last_altered), c.last_altered_by
FROM `+databricksIdent(catalog)+`.information_schema.tables c
WHERE c.table_schema <> 'information_schema' AND c.table_type = 'METRIC_VIEW'`+scope, params, databricksInline, func(_ []databricksColumn, row []*string) error {
			altered, err := databricksValue(Column{Type: "TIMESTAMP"}, row[4])
			if err != nil {
				return err
			}
			views = append(views, &databricksMetricView{name: catalog + "." + deref(row[0]) + "." + deref(row[1]),
				owner: deref(row[2]), comment: deref(row[3]), altered: altered, alteredBy: deref(row[5])})
			return nil
		}); err != nil {
			return nil, err
		}
	}
	slices.SortFunc(views, func(a, b *databricksMetricView) int { return strings.Compare(a.name, b.name) })
	return views, nil
}

// describe reads v's definition. A view Databricks won't describe, or whose
// definition doesn't read, is that view's problem and holds back no other
// view; an outage is an error, so a sync never takes one for a definition
// that is gone.
func (c *databricksClient) describe(ctx context.Context, v *databricksMetricView) error {
	var described struct {
		ViewText string                      `json:"view_text"`
		Columns  []databricksDescribedColumn `json:"columns"`
	}
	err := c.query(ctx, "DESCRIBE TABLE EXTENDED "+databricksTableName(v.name)+" AS JSON", nil, databricksInline, func(_ []databricksColumn, row []*string) error {
		if len(row) != 1 {
			return fmt.Errorf("databricks described %s in %d columns", v.name, len(row))
		}
		if err := json.Unmarshal([]byte(deref(row[0])), &described); err != nil {
			return fmt.Errorf("decode Databricks's description of %s: %w", v.name, err)
		}
		return nil
	})
	var statement *databricksStatementError
	var refusal *RefusedError
	switch {
	case errors.As(err, &statement) && errors.As(err, &refusal):
		v.problem = refusal.Message
		return nil
	case err != nil:
		return err
	}
	v.columns = described.Columns
	// Some answers keep the $$ the statement quoted the YAML with.
	text := strings.TrimSpace(described.ViewText)
	if len(text) >= 4 && strings.HasPrefix(text, "$$") && strings.HasSuffix(text, "$$") {
		text = strings.TrimSpace(text[2 : len(text)-2])
	}
	switch v.definition = text; {
	case text == "":
		v.problem = "Databricks gave no definition for it"
	case len(text) > databricksMaxDefinition:
		v.problem = fmt.Sprintf("its definition is over the %d KiB Helix reads the parts of", databricksMaxDefinition>>10)
	default:
		// An alias repeats what it names wherever it stands, so a page of
		// them could fill the worker's memory.
		var root yaml.Node
		if err := yaml.Unmarshal([]byte(text), &root); err != nil || databricksAliased(&root) || root.Decode(&v.spec) != nil {
			v.spec, v.problem = databricksMetricSpec{}, "its definition doesn't read as metric view YAML"
		}
	}
	return nil
}

// databricksAliased reports whether node holds a YAML alias.
func databricksAliased(node *yaml.Node) bool {
	return node.Kind == yaml.AliasNode || slices.ContainsFunc(node.Content, databricksAliased)
}

// databricksMetrics are one sync's metric views, described once.
type databricksMetrics struct {
	mu    sync.Mutex
	views []*databricksMetricView // nil until read
}

func databricksMetricsKey(src Source) [sha256.Size]byte {
	return sha256.Sum256([]byte(src.ConnectorID + "\x00" + string(src.Settings) + "\x00" + src.Secret))
}

// forgetMetrics drops the definitions an earlier sync of src read: each
// sync's Discover starts afresh.
func (k *databricksKind) forgetMetrics(src Source) {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.metrics, databricksMetricsKey(src))
}

// describedMetrics is src's metric views with their definitions: read now,
// or those this sync read for another of its tables.
func (k *databricksKind) describedMetrics(ctx context.Context, src Source) ([]*databricksMetricView, error) {
	key := databricksMetricsKey(src)
	k.mu.Lock()
	m := k.metrics[key]
	if m == nil {
		m = &databricksMetrics{}
		k.metrics[key] = m
		time.AfterFunc(databricksMetricsTTL, func() {
			k.mu.Lock()
			defer k.mu.Unlock()
			if k.metrics[key] == m {
				delete(k.metrics, key)
			}
		})
	}
	k.mu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.views != nil {
		return m.views, nil
	}
	c, err := k.client(src)
	if err != nil {
		return nil, err
	}
	views, err := c.metricViews(ctx)
	if err != nil {
		return nil, err
	}
	for i, v := range views {
		if i >= databricksMaxMetricViews {
			v.problem = fmt.Sprintf("past the %d metric views one connection reads the definitions of; choose fewer schemas to read it", databricksMaxMetricViews)
			continue
		}
		if err := c.describe(ctx, v); err != nil {
			return nil, fmt.Errorf("read metric view %s: %w", v.name, err)
		}
	}
	m.views = append([]*databricksMetricView{}, views...)
	return m.views, nil
}

// syncMetrics writes one of databricksMetricTables. It writes nothing until
// every view is described, so a read that fails leaves the table as it was.
func (k *databricksKind) syncMetrics(ctx context.Context, src Source, table string, w RowWriter) error {
	views, err := k.describedMetrics(ctx, src)
	if err != nil {
		return err
	}
	for _, v := range views {
		for _, row := range v.rows(table) {
			if err := w.Write(row); err != nil {
				return err
			}
		}
	}
	return nil
}

// rows are v's rows of table. The columns Databricks describes say which
// measures and dimensions there are (a definition's wildcards name none);
// the definition says how each is computed.
func (v *databricksMetricView) rows(table string) []map[string]any {
	if table == databricksMetricViewsTable {
		return []map[string]any{{"name": v.name, "comment": nilIfEmpty(cmp.Or(v.spec.Comment, v.comment)), "owner": nilIfEmpty(v.owner),
			"source": nilIfEmpty(v.spec.Source), "filter": nilIfEmpty(v.spec.Filter), "joins": nilIfEmpty(string(v.spec.Joins)),
			"yaml_version": nilIfEmpty(v.spec.Version), "definition": nilIfEmpty(v.definition),
			"last_altered": v.altered, "last_altered_by": nilIfEmpty(v.alteredBy), "problem": nilIfEmpty(v.problem)}}
	}
	var rows []map[string]any
	for _, col := range v.columns {
		defines := func(f databricksMetricField) bool { return f.defines(col.Name) }
		fields := v.spec.Measures
		measure := col.IsMeasure || slices.ContainsFunc(fields, defines)
		if measure != (table == databricksMeasuresTable) {
			continue
		}
		if !measure {
			fields = slices.Concat(v.spec.Fields, v.spec.Dimensions)
		}
		var field databricksMetricField
		if i := slices.IndexFunc(fields, defines); i >= 0 {
			field = fields[i]
		}
		row := map[string]any{"metric_view": v.name, "name": col.Name, "expression": nilIfEmpty(field.Expr),
			"description": nilIfEmpty(cmp.Or(field.Comment, col.Comment)), "display_name": nilIfEmpty(field.DisplayName),
			"synonyms": nilIfEmpty(strings.Join(field.Synonyms, ", ")), "data_type": nilIfEmpty(col.dataType()), "format": nilIfEmpty(string(field.Format))}
		if measure {
			row["window"], row["partition"] = nilIfEmpty(string(field.Window)), nilIfEmpty(string(field.Partition))
		}
		rows = append(rows, row)
	}
	return rows
}
