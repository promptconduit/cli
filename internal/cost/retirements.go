package cost

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Providers that announce their own retirement dates.
const (
	ProviderBedrock = "Amazon Bedrock"
	ProviderVertex  = "Google Vertex AI"
)

// ModelRetirement is one announced retirement: the models it matches, the
// provider that announced it and the date (YYYY-MM-DD).
type ModelRetirement struct {
	Match    *regexp.Regexp
	Provider string
	Date     string
}

// opus41 matches the ids Claude Opus 4.1 is logged under (Claude, Bedrock,
// Vertex and Cursor spellings), and not a later "4-10".
var opus41 = regexp.MustCompile(`(?i)(^|[./])claude-(opus-4[-.]1|4\.1-opus)($|[-@:])`)

// ModelRetirements is the local table of announced retirements. It only drives
// warnings: pricing never reads it. A variable so tests can swap it.
var ModelRetirements = []ModelRetirement{
	{Match: opus41, Provider: ProviderBedrock, Date: "2027-01-08"},
	{Match: opus41, Provider: ProviderVertex, Date: "2026-09-14"},
}

// Retirement is a table entry that applies to a model found in the usage data.
type Retirement struct {
	Model    string `json:"model"`
	Provider string `json:"provider"`
	Date     string `json:"date"`
	// Passed is true from the retirement date on (local calendar date).
	Passed bool `json:"passed"`
	// ProviderIdentified is false when the model id does not say which
	// provider served it, so the date applies only to users of Provider.
	ProviderIdentified bool `json:"provider_identified"`
}

// providerOf reads the provider from a model id: Bedrock ids carry
// "anthropic." and Vertex ids "@<date>". "" means the id does not say.
func providerOf(model string) string {
	m := strings.ToLower(model)
	switch {
	case strings.Contains(m, "anthropic."):
		return ProviderBedrock
	case strings.Contains(m, "@"):
		return ProviderVertex
	}
	return ""
}

// RetirementsFor returns the retirements that apply to the models, sorted by
// model then provider. A model whose id names a provider gets only that
// provider's entry. Never nil, so it serializes as [].
func RetirementsFor(models []string, now time.Time) []Retirement {
	today := now.Format("2006-01-02")
	out := []Retirement{}
	seen := map[string]bool{}
	for _, model := range models {
		if seen[model] {
			continue
		}
		seen[model] = true
		provider := providerOf(model)
		for _, r := range ModelRetirements {
			if !r.Match.MatchString(model) || (provider != "" && provider != r.Provider) {
				continue
			}
			out = append(out, Retirement{
				Model: model, Provider: r.Provider, Date: r.Date,
				Passed: today >= r.Date, ProviderIdentified: provider != "",
			})
		}
	}
	sortRetirements(out)
	return out
}

func sortRetirements(rs []Retirement) {
	sort.SliceStable(rs, func(i, j int) bool {
		if rs[i].Model != rs[j].Model {
			return rs[i].Model < rs[j].Model
		}
		return rs[i].Provider < rs[j].Provider
	})
}

// RetirementWarnings renders one line per affected model. Entries repeated
// across lists (one per day row, say) are shown once.
func RetirementWarnings(lists ...[]Retirement) []string {
	var all []Retirement
	seen := map[Retirement]bool{}
	for _, list := range lists {
		for _, r := range list {
			if !seen[r] {
				seen[r] = true
				all = append(all, r)
			}
		}
	}
	sortRetirements(all)

	var lines []string
	for i := 0; i < len(all); {
		model, identified := all[i].Model, all[i].ProviderIdentified
		var dates []string
		for ; i < len(all) && all[i].Model == model; i++ {
			state := "upcoming"
			if all[i].Passed {
				state = "passed"
			}
			dates = append(dates, fmt.Sprintf("%s on %s (%s)", all[i].Provider, all[i].Date, state))
		}
		line := fmt.Sprintf("Retirement: %s retires on %s.", model, strings.Join(dates, ", "))
		if !identified {
			line = fmt.Sprintf("Retirement: %s has provider-specific retirement dates: %s. The log does not say which provider you use; a date applies only on that provider.",
				model, strings.Join(dates, ", "))
		}
		lines = append(lines, line)
	}
	return lines
}
