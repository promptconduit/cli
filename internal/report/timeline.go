package report

import (
	"math"
	"sort"
	"time"

	"github.com/promptconduit/cli/internal/cost"
)

const (
	binMinutes = 10
	binsPerDay = 24 * 60 / binMinutes
	// spanGap is the quiet time that ends a stretch of work. A session left
	// open overnight isn't drawn through the night.
	spanGap = 10 * time.Minute
)

// day is one line of the page's strip chart.
type day struct {
	Date     string  `json:"date"`
	USD      float64 `json:"usd"`
	Requests int     `json:"requests"`
	Sessions int     `json:"sessions"`
	// Peak is the most sessions at work in the same moment.
	Peak int `json:"peak"`
	// Bins holds the dollars of every ten minutes of the local day.
	Bins []float64 `json:"bins"`
	// Expired lists the bins where a session came back to an expired cache.
	Expired map[int]float64 `json:"expired,omitempty"`
	Repos   []dayRepo       `json:"repos"`
}

type dayRepo struct {
	Name  string  `json:"name"`
	USD   float64 `json:"usd"`
	Spans []span  `json:"spans"`
}

// span is one stretch of work in a session, in minutes of the local day.
type span struct {
	Start    int     `json:"start"`
	End      int     `json:"end"`
	USD      float64 `json:"usd"`
	Requests int     `json:"requests"`
	Session  string  `json:"session"`
	Title    string  `json:"title,omitempty"`

	from, to time.Time
}

type stripKey struct{ date, repo, session string }

type timeline struct {
	loc    *time.Location
	byDate map[string]*day
	reqs   map[stripKey][]cost.ScannedRequest
}

func newTimeline(loc *time.Location) *timeline {
	return &timeline{loc: loc, byDate: map[string]*day{}, reqs: map[stripKey][]cost.ScannedRequest{}}
}

func (t *timeline) add(q cost.ScannedRequest, repo string) {
	at := q.Time.In(t.loc)
	date := at.Format("2006-01-02")
	d := t.byDate[date]
	if d == nil {
		d = &day{Date: date, Bins: make([]float64, binsPerDay), Expired: map[int]float64{}}
		t.byDate[date] = d
	}
	bin := minuteOf(at) / binMinutes
	d.USD += q.USD
	d.Requests++
	d.Bins[bin] += q.USD
	if q.Rebuild != nil && q.Rebuild.Cause == cost.RebuildIdle {
		d.Expired[bin] += q.Rebuild.USD
	}
	k := stripKey{date, repo, q.SessionID}
	t.reqs[k] = append(t.reqs[k], q)
}

func minuteOf(t time.Time) int { return t.Hour()*60 + t.Minute() }

// days returns every day of the window, oldest first, quiet ones included.
func (t *timeline) days(now time.Time, n int, titles map[string]string) []day {
	type repoKey struct{ date, repo string }
	repos := map[repoKey]*dayRepo{}
	sessions := map[string]map[string]bool{}
	for k, reqs := range t.reqs {
		if sessions[k.date] == nil {
			sessions[k.date] = map[string]bool{}
		}
		sessions[k.date][k.session] = true
		r := repos[repoKey{k.date, k.repo}]
		if r == nil {
			r = &dayRepo{Name: k.repo}
			repos[repoKey{k.date, k.repo}] = r
		}
		sort.Slice(reqs, func(i, j int) bool { return reqs[i].Time.Before(reqs[j].Time) })
		for i := range reqs {
			q := reqs[i]
			r.USD += q.USD
			at := minuteOf(q.Time.In(t.loc))
			if last := len(r.Spans) - 1; i == 0 || q.Time.Sub(reqs[i-1].Time) > spanGap {
				r.Spans = append(r.Spans, span{Start: at, End: at, USD: q.USD, Requests: 1, Session: k.session, Title: titles[k.session], from: q.Time, to: q.Time})
			} else {
				s := &r.Spans[last]
				s.End, s.to = max(at, s.End), q.Time
				s.USD += q.USD
				s.Requests++
			}
		}
	}
	for k, r := range repos {
		sort.Slice(r.Spans, func(i, j int) bool {
			a, b := r.Spans[i], r.Spans[j]
			if !a.from.Equal(b.from) {
				return a.from.Before(b.from)
			}
			return a.Session < b.Session
		})
		t.byDate[k.date].Repos = append(t.byDate[k.date].Repos, *r)
	}

	out := make([]day, 0, n)
	for d := Start(now, n); !d.After(now); d = d.AddDate(0, 0, 1) {
		date := d.Format("2006-01-02")
		x := t.byDate[date]
		if x == nil {
			out = append(out, day{Date: date, Bins: []float64{}, Repos: []dayRepo{}})
			continue
		}
		x.Sessions = len(sessions[date])
		x.Peak = peak(x.Repos)
		for i := range x.Bins {
			x.Bins[i] = cents(x.Bins[i])
		}
		sort.Slice(x.Repos, func(i, j int) bool {
			if x.Repos[i].USD != x.Repos[j].USD {
				return x.Repos[i].USD > x.Repos[j].USD
			}
			return x.Repos[i].Name < x.Repos[j].Name
		})
		out = append(out, *x)
	}
	return out
}

// peak is the most spans open at once.
func peak(repos []dayRepo) int {
	type edge struct {
		at    time.Time
		delta int
	}
	var edges []edge
	for _, r := range repos {
		for _, s := range r.Spans {
			edges = append(edges, edge{s.from, 1}, edge{s.to.Add(time.Nanosecond), -1})
		}
	}
	sort.Slice(edges, func(i, j int) bool {
		if !edges[i].at.Equal(edges[j].at) {
			return edges[i].at.Before(edges[j].at)
		}
		return edges[i].delta < edges[j].delta
	})
	open, most := 0, 0
	for _, e := range edges {
		open += e.delta
		most = max(most, open)
	}
	return most
}

func cents(v float64) float64 { return math.Round(v*1e4) / 1e4 }
