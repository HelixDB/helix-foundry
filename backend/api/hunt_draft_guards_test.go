package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/findings"
)

// supportWorld is an ontology that shares nothing with the VC sample: customers, their tickets and invoices.
func supportWorld(goal string, values draftValues) draftWorld {
	return draftWorld{
		goal:   goal,
		values: values,
		schema: findings.Schema{Types: map[string]findings.SchemaType{
			"Customer": {Props: map[string]findings.PropType{"name": findings.PropText, "area": findings.PropText, "topics": findings.PropText, "sale": findings.PropText, "sales": findings.PropText,
				"founded": findings.PropNumber, "employees": findings.PropNumber, "joined_on": findings.PropDate}},
			"Ticket":  {Props: map[string]findings.PropType{"state": findings.PropText, "opened_on": findings.PropDate}},
			"Invoice": {Props: map[string]findings.PropType{"total": findings.PropNumber, "paid_on": findings.PropDate}},
		}},
	}
}

// supportHunt is a hunt over customers that tests the given numbers: a floor on each in the match, and, for the
// invoice total, as the success.
func supportHunt(t *testing.T, founded, employees, total any) draftAnswer {
	t.Helper()
	cond := func(prop string, v any) string {
		if v == nil {
			return ""
		}
		return fmt.Sprintf(`{"prop":%q,"op":">=","value":%v}`, prop, v)
	}
	var where []string
	for _, c := range []string{cond("founded", founded), cond("employees", employees)} {
		if c != "" {
			where = append(where, c)
		}
	}
	success := ""
	if total != nil {
		success = `,"success":{"name":"paid","any":[{"start":{"type":"Customer","where":[]},"steps":[{"via":"billed","dir":"out","to":"Invoice","where":[` + cond("total", total) + `]}],"date":{"at":1,"prop":"paid_on"}}]}`
	}
	return huntOf(t, `{"subject":"Customer","match":[{"name":"fit","any":[{"start":{"type":"Customer","where":[`+strings.Join(where, ",")+`]},"steps":[]}]}],
	 "alternatives":[{"name":"a","anchor":{"known":{"name":"k","any":[{"start":{"type":"Customer","where":[]},"steps":[],"date":{"at":0,"prop":"joined_on"}}]}},"absent":[]`+success+`}]}`)
}

func TestTheNumbersTheWordsCarry(t *testing.T) {
	for goal, want := range map[string][]float64{
		"5 million or more":                     {5e6},
		"raised $10M":                           {1e7},
		"between 500k and 2.5 million":          {5e5, 2.5e6},
		"at least 5,000,000":                    {5e6},
		"5000000":                               {5e6},
		"a million":                             {1e6},
		"half a million":                        {5e5},
		"two and a half million":                {2.5e6},
		"a hundred thousand":                    {1e5},
		"two million five hundred thousand":     {2.5e6},
		"5-10 million":                          {5e6, 1e7},
		"founded since 2020":                    {2020},
		"1000 employees":                        {1000},
		"Series A, an M&A target, a B Corp, am": nil,
	} {
		var got []float64
		for _, n := range goalNumbers(goal) {
			got = append(got, n.value)
		}
		assert.ElementsMatch(t, want, got, goal)
	}
	sums := func(goal string) []float64 {
		var out []float64
		for _, n := range goalNumbers(goal) {
			if n.sum {
				out = append(out, n.value)
			}
		}
		return out
	}
	assert.Empty(t, sums("founded since 2020 with 1000 employees"), "a year and a head count are numbers the hunt may test, not ones it must")
	assert.Equal(t, []float64{5e6}, sums("founded since 2020, at least 5 million"))
	assert.Equal(t, []float64{5e5}, sums("half a million"))
	assert.Equal(t, []float64{1000}, sums("1,000 seats"), "thousands written with a comma are a sum")
}

func TestAHuntOverAnotherOntologyIsNotRefusedForTheNumbersItTests(t *testing.T) {
	for name, c := range map[string]struct {
		goal                      string
		founded, employees, total any
	}{
		"a year":                    {"customers founded since 2020", 2020, nil, nil},
		"a head count":              {"customers with at least 1000 employees", nil, 1000, nil},
		"a number in digits":        {"customers that paid an invoice of 5000000 or more", nil, nil, 5000000},
		"half a million":            {"customers that paid half a million or more", nil, nil, 500000},
		"a year and a sum":          {"customers founded since 2020 that paid 2.5 million or more", 2020, nil, 2500000},
		"words that look like sums": {"customers in M&A or a B Corp that paid 5M, am I right, ab", nil, nil, 5000000},
	} {
		t.Run(name, func(t *testing.T) {
			h := supportHunt(t, c.founded, c.employees, c.total)
			require.NoError(t, h.derive(supportWorld(c.goal, nil)))
		})
	}
	t.Run("a number the words don't carry is refused", func(t *testing.T) {
		h := supportHunt(t, 2021, nil, nil)
		err := h.derive(supportWorld("customers founded since 2020", nil))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "2021, which is no number of the goal")
	})
	t.Run("a sum the hunt leaves out is refused", func(t *testing.T) {
		h := supportHunt(t, nil, nil, nil)
		err := h.derive(supportWorld("customers that paid 5 million", nil))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "names 5000000 but no condition")
	})
}

func TestAListIsKnownFromTheDataNotFromAName(t *testing.T) {
	values := draftValues{"Customer": {
		"area":   {Values: []string{"health", "retail"}, Complete: true},
		"topics": {Values: []string{"retail; health", "health"}, Complete: true},
		"sale":   {Values: []string{"direct", "partner"}, Complete: true},
		"sales":  {Values: []string{"direct", "partner"}, Complete: true},
	}}
	w := supportWorld("x", values)
	branch := func(prop, op, value string) string {
		return fmt.Sprintf(`{"start":{"type":"Customer","where":[{"prop":%q,"op":%q,"value":%q}]},"steps":[]}`, prop, op, value)
	}
	h := huntOf(t, `{"subject":"Customer","match":[
	  {"name":"a","any":[`+branch("area", "=", "health")+`,`+branch("topics", "contains", "health")+`]},
	  {"name":"b","any":[`+branch("sale", "=", "direct")+`,`+branch("sales", "=", "direct")+`]}],"alternatives":[]}`)
	h.dropListBranches(w)
	assert.Equal(t, []string{`Customer[area = "health"]`}, lines(h.Match[0]), "a list that is not named as any plural is still a list: its values say it")
	assert.Len(t, h.Match[1].Any, 2, "a plural name of a property that holds one value each is no list")
}

func TestAnEmptySuccessIsDraftedAndWarnedOf(t *testing.T) {
	c, err := findings.ParseCriteria([]byte(huntCriteria("Customer", "retail")))
	require.NoError(t, err)
	got, err := json.Marshal(emptyWarnings(c, []huntCount{{name: "thesis", count: 4}, {name: "passed_deal", count: 3}, {name: "later_round"}}))
	require.NoError(t, err)
	assert.JSONEq(t, `["criterion \"later_round\" finds no record in the data yet"]`, string(got))
}
