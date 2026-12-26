package enrich

import (
	"errors"
	"os"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// sleepyEnricher sleeps, tracking how many stateful enrichers overlap.
type sleepyEnricher struct {
	slug     string
	d        time.Duration
	inFlight *atomic.Int32
	maxSeen  *atomic.Int32
	order    *[]string
	mu       *sync.Mutex
}

func (s sleepyEnricher) Slug() string          { return s.slug }
func (s sleepyEnricher) Applies(*Context) bool { return true }
func (s sleepyEnricher) Enrich(*Context) (any, error) {
	if s.inFlight != nil {
		n := s.inFlight.Add(1)
		for {
			m := s.maxSeen.Load()
			if n <= m || s.maxSeen.CompareAndSwap(m, n) {
				break
			}
		}
		defer s.inFlight.Add(-1)
	}
	if s.order != nil {
		s.mu.Lock()
		*s.order = append(*s.order, s.slug)
		s.mu.Unlock()
	}
	time.Sleep(s.d)
	return s.slug, nil
}

type statefulSleepy struct{ sleepyEnricher }

func (statefulSleepy) usesSessionState() {}

type barrier struct {
	left atomic.Int32
	all  chan struct{}
}

type barrierEnricher struct {
	slug string
	b    *barrier
}

func (e barrierEnricher) Slug() string          { return e.slug }
func (e barrierEnricher) Applies(*Context) bool { return true }
func (e barrierEnricher) Enrich(*Context) (any, error) {
	if e.b.left.Add(-1) == 0 {
		close(e.b.all)
	}
	select {
	case <-e.b.all:
		return e.slug, nil
	case <-time.After(2 * time.Second): // under enricherTimeout
		return nil, errors.New("the other enrichers never started")
	}
}

func TestRun_IndependentEnrichersRunConcurrently(t *testing.T) {
	// Each enricher waits until all four have started, which can only happen
	// when Run overlaps them.
	b := &barrier{all: make(chan struct{})}
	b.left.Store(4)
	withRegistry(t,
		barrierEnricher{"a", b},
		barrierEnricher{"b", b},
		barrierEnricher{"c", b},
		barrierEnricher{"d", b},
	)
	out := Run(&Context{})
	for _, s := range []string{"a", "b", "c", "d"} {
		if string(out[s]) != `"`+s+`"` {
			t.Errorf("slug %s = %s; independent enrichers must overlap", s, out[s])
		}
	}
}

func TestRun_SessionStateEnrichersNeverOverlapAndKeepOrder(t *testing.T) {
	var inFlight, maxSeen atomic.Int32
	var order []string
	var mu sync.Mutex
	mk := func(slug string) Enricher {
		return statefulSleepy{sleepyEnricher{slug: slug, d: 2 * time.Millisecond, inFlight: &inFlight, maxSeen: &maxSeen, order: &order, mu: &mu}}
	}
	withRegistry(t, mk("s1"), sleepyEnricher{slug: "p", d: 2 * time.Millisecond}, mk("s2"), mk("s3"))
	for i := 0; i < 5; i++ {
		order = nil
		out := Run(&Context{})
		if len(out) != 4 {
			t.Fatalf("out = %v", out)
		}
		if got := strings.Join(order, ","); got != "s1,s2,s3" {
			t.Fatalf("stateful order = %s, want registration order", got)
		}
	}
	if maxSeen.Load() != 1 {
		t.Fatalf("stateful enrichers overlapped (max %d in flight)", maxSeen.Load())
	}
}

// TestSessionStateUsersAreMarked fails if an enricher file calls
// loadState/saveState but its enricher doesn't implement sessionStateUser —
// it would then run concurrently with the others and race on the state file.
func TestSessionStateUsersAreMarked(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	typeRE := regexp.MustCompile(`(?m)^type (\w+Enricher) struct`)
	marked := map[string]bool{}
	for _, e := range registry {
		if _, ok := e.(sessionStateUser); ok {
			marked[reflect.TypeOf(e).Name()] = true
		}
	}
	checked := 0
	for _, ent := range entries {
		name := ent.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || name == "state.go" {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(src), "saveState(") {
			t.Errorf("%s calls saveState directly; state writes must go through updateState (locked)", name)
		}
		if !strings.Contains(string(src), "loadState(") && !strings.Contains(string(src), "updateState(") {
			continue
		}
		for _, m := range typeRE.FindAllStringSubmatch(string(src), -1) {
			checked++
			if !marked[m[1]] {
				t.Errorf("%s (%s) uses session state but does not implement sessionStateUser", m[1], name)
			}
		}
	}
	if checked < 4 {
		t.Fatalf("expected to check at least the prompt/cost/subagent/turn enrichers, checked %d", checked)
	}
}

// TestRun_RealRegistryConcurrentIsRaceFree drives the real enrichers through a
// prompt -> subagent -> stop sequence (run under -race in CI).
func TestRun_RealRegistryConcurrentIsRaceFree(t *testing.T) {
	// The trace enricher writes under client.ConfigDir(); keep it (and anything
	// else resolving the home dir) inside the test's temp dir.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	SetStateDirForTest(t.TempDir())
	t.Cleanup(func() { SetStateDirForTest("") })
	events := []string{"SessionStart", "UserPromptSubmit", "PreToolUse", "SubagentStart", "PostToolUse", "SubagentStop", "Stop"}
	for _, ev := range events {
		Run(&Context{
			Tool:      "claude-code",
			HookEvent: ev,
			SessionID: "race-session",
			RawEvent:  map[string]interface{}{"hook_event_name": ev, "prompt": "hi", "agent_id": "a1", "tool_name": "Bash", "tool_use_id": "t1"},
			RawJSON:   []byte(`{}`),
		})
	}
	st := loadState("race-session")
	if st.PromptCount != 1 {
		t.Fatalf("prompt count = %d, want 1", st.PromptCount)
	}
	if st.TurnStartedAt != "" {
		t.Fatalf("turn should be closed by Stop, got %q", st.TurnStartedAt)
	}
}
