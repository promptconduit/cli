package cmd

import (
	"fmt"
	"io"
	"time"

	"github.com/promptconduit/cli/internal/cost"
)

// retirementNow is the clock behind the retirement "passed" flag.
var retirementNow = time.Now

// sessionReport is `cost --json`: the session summary plus the retirements of
// the models it used.
type sessionReport struct {
	cost.SessionSummary
	Retirements []cost.Retirement `json:"retirements"`
}

func newSessionReport(s cost.SessionSummary) sessionReport {
	models := make([]string, len(s.ByModel))
	for i, m := range s.ByModel {
		models[i] = m.Model
	}
	return sessionReport{s, cost.RetirementsFor(models, retirementNow())}
}

// addModel notes a model used by the row's requests.
func (d *costDay) addModel(model string) {
	if d.models == nil {
		d.models = map[string]bool{}
	}
	d.models[model] = true
}

func (d *costDay) finishRetirements() {
	models := make([]string, 0, len(d.models))
	for m := range d.models {
		models = append(models, m)
	}
	d.Retirements = cost.RetirementsFor(models, retirementNow())
}

func printRetirementWarnings(out io.Writer, lists ...[]cost.Retirement) {
	for _, line := range cost.RetirementWarnings(lists...) {
		_, _ = fmt.Fprintln(out, line)
	}
}

func dayRetirements(days []costDay) [][]cost.Retirement {
	out := make([][]cost.Retirement, len(days))
	for i, d := range days {
		out[i] = d.Retirements
	}
	return out
}
