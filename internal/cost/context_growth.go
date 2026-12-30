package cost

import "sort"

const (
	// contextGrowthMinRequests is the fewest main-thread requests a session
	// needs before its growth is judged.
	contextGrowthMinRequests = 30
	// contextGrowthSample is how many requests make up each end of the
	// comparison.
	contextGrowthSample = 10
	// contextGrowthWarnRatio is the latest/first median input ratio that warns.
	contextGrowthWarnRatio = 3.0
)

// ContextGrowth compares the latest main-thread requests of a session with its
// first ones. Input counts are all input-side tokens: fresh input, cache reads
// and cache writes.
type ContextGrowth struct {
	// Requests is the number of main-thread requests (subagents excluded).
	Requests                int     `json:"requests"`
	FirstMedianInputTokens  float64 `json:"first_median_input_tokens"`
	LatestMedianInputTokens float64 `json:"latest_median_input_tokens"`
	// Ratio is latest over first median input tokens.
	Ratio float64 `json:"ratio"`
	// The USD medians are null when any compared request is unpriced.
	FirstMedianUSD  *float64 `json:"first_median_usd"`
	LatestMedianUSD *float64 `json:"latest_median_usd"`
	// Warning is true when Ratio reached the warning threshold.
	Warning bool `json:"warning"`
}

// mainRequest is what context growth and model changes need from one
// main-thread request.
type mainRequest struct {
	ts     string
	model  string
	input  int64
	usd    float64
	priced bool
}

// contextGrowth returns nil when there is too little data to compare.
func contextGrowth(reqs []mainRequest) *ContextGrowth {
	if len(reqs) < contextGrowthMinRequests {
		return nil
	}
	ordered := append([]mainRequest(nil), reqs...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].ts < ordered[j].ts })

	firstInput, firstUSD := sampleMedians(ordered[:contextGrowthSample])
	latestInput, latestUSD := sampleMedians(ordered[len(ordered)-contextGrowthSample:])
	if firstInput <= 0 {
		return nil
	}
	g := &ContextGrowth{
		Requests:                len(ordered),
		FirstMedianInputTokens:  firstInput,
		LatestMedianInputTokens: latestInput,
		Ratio:                   latestInput / firstInput,
	}
	if firstUSD != nil && latestUSD != nil {
		g.FirstMedianUSD, g.LatestMedianUSD = firstUSD, latestUSD
	}
	g.Warning = g.Ratio >= contextGrowthWarnRatio
	return g
}

func sampleMedians(reqs []mainRequest) (input float64, usd *float64) {
	inputs := make([]float64, len(reqs))
	costs := make([]float64, len(reqs))
	priced := true
	for i, r := range reqs {
		inputs[i], costs[i] = float64(r.input), r.usd
		priced = priced && r.priced
	}
	if priced {
		m := medianOf(costs)
		usd = &m
	}
	return medianOf(inputs), usd
}

// medianOf sorts v in place and returns its median. v must not be empty.
func medianOf(v []float64) float64 {
	sort.Float64s(v)
	n := len(v)
	if n%2 == 1 {
		return v[n/2]
	}
	return (v[n/2-1] + v[n/2]) / 2
}
