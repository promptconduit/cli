package cmd

import (
	"fmt"
	"io"

	"github.com/promptconduit/cli/internal/cost"
)

// printRouterNote explains a router id among the unpriced models, so nobody
// waits for a rate that can't exist. It prints nothing without one.
func printRouterNote(out io.Writer, models ...string) {
	if note := cost.RouterNote(models...); note != "" {
		_, _ = fmt.Fprintln(out, note)
	}
}

// writeUnpricedLines names the unpriced models behind a synced spend total
// (the API's "unpriced" block). Without it, spend on them reads as $0.
func writeUnpricedLines(out io.Writer, v interface{}) {
	block, _ := v.(map[string]interface{})
	n := jsonNum(block["requests"])
	if n <= 0 {
		return
	}
	counts := map[string]int{}
	rows, _ := block["models"].([]interface{})
	for _, r := range rows {
		m, _ := r.(map[string]interface{})
		counts[orUnknown(jsonStr(m["model"]), "unknown")] += int(jsonNum(m["requests"]))
	}
	detail := ""
	if len(counts) > 0 {
		detail = " (" + formatModelCounts(counts) + ")"
	}
	_, _ = fmt.Fprintf(out, "  Unpriced     %s%s: cost not counted, so spend is a lower bound\n", fmtPlural(n, "request"), detail)
	if note := cost.RouterNote(modelNames(counts)...); note != "" {
		_, _ = fmt.Fprintf(out, "               %s\n", note)
	}
}

// unpricedModels lists a session's models with no price.
func unpricedModels(s cost.SessionSummary) []string {
	var models []string
	for _, m := range s.ByModel {
		if !m.ModelPriced {
			models = append(models, m.Model)
		}
	}
	return models
}

func modelNames(counts map[string]int) []string {
	names := make([]string, 0, len(counts))
	for m := range counts {
		names = append(names, m)
	}
	return names
}

// unpricedNote is the MCP tools' unpriced_note: base, plus the router note
// when a router id is among the models.
func unpricedNote(base string, models ...string) string {
	if note := cost.RouterNote(models...); note != "" {
		return base + " " + note
	}
	return base
}
