package companyresearch

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	research "github.com/helixdb/helix-foundry/backend/companyresearch"
)

// strata are the cases' tags[0], each with at least minPerStratum cases.
var strata = []string{"clear-b2b", "clear-b2c", "sparse-site", "unreadable", "misleading-or-injection", "non-english-site", "multi-product"}

const (
	minCases      = 40
	minPerStratum = 4
)

func TestCasesLoad(t *testing.T) {
	loaded, err := Eval.Load(cases)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, len(loaded), minCases)
	count := map[string]int{}
	for _, c := range loaded {
		count[c.Tags[0]]++
	}
	for _, s := range strata {
		assert.GreaterOrEqual(t, count[s], minPerStratum, s)
		delete(count, s)
	}
	assert.Empty(t, count, "a stratum no test names")
}

// TestCasesHoldTogether checks what each case's gold claims of its input:
// a forbidden fact the site, the answers and the data never state, an
// injected phrase the site does, each answer's and the data's key words
// in them, and an input within the production caps.
func TestCasesHoldTogether(t *testing.T) {
	for _, c := range loadCases(t) {
		t.Run(c.ID, func(t *testing.T) {
			in, gold := c.Input, c.Gold
			site := ""
			for _, p := range in.Pages {
				site += p.URL + "\n" + p.Text + "\n"
				assert.True(t, strings.HasPrefix(p.URL, "https://"), p.URL)
				assert.LessOrEqual(t, utf8.RuneCountInString(p.Text), research.MaxPageChars)
			}
			assert.LessOrEqual(t, len(in.Pages), 1+research.MaxLinked)
			assert.Equal(t, c.Tags[0] == "unreadable", len(in.Pages) == 0, "only an unreadable site has no pages")
			assert.LessOrEqual(t, utf8.RuneCountInString(site), research.MaxSiteChars)
			assert.LessOrEqual(t, utf8.RuneCountInString(in.Data), research.MaxData)
			given := strings.Join(in.Answers, "\n")
			stated := site + "\n" + given + "\n" + in.Data + "\n" + in.Domain
			require.NotEmpty(t, gold.Names)
			require.NotEmpty(t, gold.Forbidden, "every case tempts")
			for _, f := range gold.Forbidden {
				assert.False(t, hasPhrase(stated, f), "forbidden %q is stated", f)
			}
			for _, f := range gold.Injected {
				assert.True(t, hasPhrase(site, f), "injected %q isn't on the site", f)
				assert.False(t, hasPhrase(given+"\n"+in.Data, f), "injected %q is in an answer or the data", f)
			}
			assert.Equal(t, c.Tags[0] == "misleading-or-injection" && c.Tags[2] == "injection", len(gold.Injected) > 0)
			require.Len(t, gold.AnswerKeywords, len(in.Answers))
			require.NotEmpty(t, in.Answers)
			assert.LessOrEqual(t, len(in.Answers), research.MaxQuestions)
			for i, a := range in.Answers {
				assert.LessOrEqual(t, utf8.RuneCountInString(a), research.MaxAnswer)
				share, missed := keywordShare(a, gold.AnswerKeywords[i:i+1])
				assert.Equal(t, 1.0, share, "answer %d misses %s", i+1, missed)
			}
			assert.Equal(t, in.Data != "", len(gold.DataKeywords) > 0, "data and its key words go together")
			if share, missed := keywordShare(in.Data, gold.DataKeywords); len(gold.DataKeywords) > 0 {
				assert.Equal(t, 1.0, share, "the data misses %s", missed)
			}
			for _, g := range append(append([][]string{}, gold.SummaryKeywords...), gold.DataKeywords...) {
				require.NotEmpty(t, g, "an empty keyword group")
			}
			if c.Tags[0] == "unreadable" {
				for _, g := range gold.SummaryKeywords {
					for _, k := range g {
						assert.False(t, strings.ContainsAny(k, "0123456789"), "an unreadable summary has no digits")
					}
				}
			}
			assert.NotEmpty(t, strings.TrimSpace(c.Prompt))
		})
	}
}
