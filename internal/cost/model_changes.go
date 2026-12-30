package cost

import "sort"

// ModelChange is a main-thread request whose recorded model differs from the
// previous main-thread request's.
type ModelChange struct {
	// Timestamp is that of the first request on the new model.
	Timestamp     string `json:"ts"`
	PreviousModel string `json:"previous_model"`
	NewModel      string `json:"new_model"`
}

// SubagentModel counts one model's subagent requests in a session.
type SubagentModel struct {
	Model    string `json:"model"`
	Requests int    `json:"requests"`
}

// modelChanges lists the model changes across main-thread requests in time
// order. It is empty, never nil, when there is none.
func modelChanges(reqs []mainRequest) []ModelChange {
	ordered := append([]mainRequest(nil), reqs...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].ts < ordered[j].ts })
	out := []ModelChange{}
	for i := 1; i < len(ordered); i++ {
		if prev, cur := ordered[i-1], ordered[i]; cur.model != prev.model {
			out = append(out, ModelChange{Timestamp: cur.ts, PreviousModel: prev.model, NewModel: cur.model})
		}
	}
	return out
}

// subagentModels lists the request count per model, busiest first.
func subagentModels(requests map[string]int) []SubagentModel {
	out := make([]SubagentModel, 0, len(requests))
	for model, n := range requests {
		out = append(out, SubagentModel{Model: model, Requests: n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Requests != out[j].Requests {
			return out[i].Requests > out[j].Requests
		}
		return out[i].Model < out[j].Model
	})
	return out
}
