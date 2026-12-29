package eventlog

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var segNow = time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

func smallSegments(t *testing.T, n int64) {
	t.Helper()
	prev := SegmentBytes
	SegmentBytes = n
	t.Cleanup(func() { SegmentBytes = prev })
}

func event(id string, at time.Time) string {
	return fmt.Sprintf(`{"schema":2,"event_id":"%s","captured_at":"%s"}`, id, at.Format(time.RFC3339)) + "\n"
}

func addSegment(t *testing.T, closed time.Time, content string) string {
	t.Helper()
	p := filepath.Join(Dir(), segmentPrefix+closed.Format(segmentLayout)+segmentSuffix)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func writeLive(t *testing.T, content string) {
	t.Helper()
	if err := os.WriteFile(EventsJSONLPath(), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readLog(t *testing.T, since time.Time) string {
	t.Helper()
	r, err := Open(EventsJSONLPath(), since)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func daysAgo(n int) time.Time { return segNow.AddDate(0, 0, -n) }

// The upgrade: an existing log over the segment size is closed as it is by the
// next capture, and nothing in it changes.
func TestCaptureClosesAFullLogWithoutChangingIt(t *testing.T) {
	withTempDir(t)
	fixedNow(t, segNow)
	smallSegments(t, 100)
	old := event("a", daysAgo(29)) + event("b", daysAgo(1))
	writeLive(t, old)

	RecordCapture([]byte(strings.TrimSuffix(event("c", segNow), "\n")))

	segs, err := segmentsOf(EventsJSONLPath())
	if err != nil || len(segs) != 1 {
		t.Fatalf("segments = %v, %v; want one", segs, err)
	}
	if b, _ := os.ReadFile(segs[0].path); string(b) != old {
		t.Errorf("the closed log changed:\n%s", b)
	}
	if got := readLog(t, time.Time{}); got != old+event("c", segNow) {
		t.Errorf("whole log = %s", got)
	}
	if n, ok := CountCaptured(); !ok || n != 3 {
		t.Errorf("CountCaptured = %d, %v", n, ok)
	}
}

func TestAFullLogStaysPutWhileAPruneRuns(t *testing.T) {
	withTempDir(t)
	smallSegments(t, 10)
	writeLive(t, event("a", segNow))
	release, ok := tryPruneLock()
	if !ok {
		t.Fatal("no lock")
	}
	defer release()
	RecordCapture([]byte(`{"schema":2,"event_id":"b"}`))
	if segs, _ := segmentsOf(EventsJSONLPath()); len(segs) != 0 {
		t.Fatalf("closed the live file under a running prune: %v", segs)
	}
	if got := len(readEventLines(t)); got != 2 {
		t.Fatalf("%d lines, want 2", got)
	}
}

func TestOpenSkipsSegmentsClosedBeforeSince(t *testing.T) {
	withTempDir(t)
	addSegment(t, daysAgo(5), event("old", daysAgo(6)))
	addSegment(t, daysAgo(2), strings.TrimSuffix(event("mid", daysAgo(3)), "\n")) // cut short
	writeLive(t, event("new", segNow))
	for _, other := range []string{"events-notes.jsonl", "events.jsonl.archive-20261008"} {
		if err := os.WriteFile(filepath.Join(Dir(), other), []byte("no\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := readLog(t, daysAgo(4)), event("mid", daysAgo(3))+event("new", segNow); got != want {
		t.Errorf("since 4 days ago:\n%s", got)
	}
	if got := readLog(t, time.Time{}); strings.Count(got, "\n") != 3 {
		t.Errorf("whole log:\n%s", got)
	}
}

func TestTailReadsAcrossSegments(t *testing.T) {
	withTempDir(t)
	a, b, c := event("a", daysAgo(3)), event("b", daysAgo(2)), event("c", daysAgo(1))
	addSegment(t, daysAgo(2), a+b)
	writeLive(t, c+`{"partial`)
	for n, want := range map[int]string{1: c, 2: b + c, 9: a + b + c, 0: a + b + c} {
		got, pos, err := Tail(EventsJSONLPath(), n)
		if err != nil || got != want || pos.Offset != int64(len(c)) {
			t.Errorf("Tail(%d) = %q at %+v, %v; want %q", n, got, pos, err, want)
		}
	}
	writeLive(t, c)
	data, partial, err := TailBytes(EventsJSONLPath(), int64(len(b+c)-3))
	if err != nil || !partial || string(data) != (b + c)[3:] {
		t.Errorf("TailBytes = %q partial=%v %v", data, partial, err)
	}
	data, partial, _ = TailBytes(EventsJSONLPath(), 1<<20)
	if partial || string(data) != a+b+c {
		t.Errorf("whole TailBytes = %q partial=%v", data, partial)
	}
}

func resume(t *testing.T, pos Position) (string, Position, bool) {
	t.Helper()
	r, err := Resume(EventsJSONLPath(), pos, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var b strings.Builder
	if err := r.Lines(func(l []byte) { b.Write(l) }); err != nil {
		t.Fatal(err)
	}
	return b.String(), r.Position(), r.Reset
}

func TestResumeGoesOnInTheFileThatWasClosed(t *testing.T) {
	withTempDir(t)
	fixedNow(t, segNow)
	a, b, c := event("a", segNow), event("b", segNow), event("c", segNow)
	writeLive(t, a)
	got, pos, _ := resume(t, Position{})
	if got != a {
		t.Fatalf("first read = %q", got)
	}
	writeLive(t, a+b)
	smallSegments(t, 1)
	closeFullSegment(EventsJSONLPath())
	// No live file yet.
	got, mid, reset := resume(t, pos)
	if got != b || reset {
		t.Fatalf("after the close = %q reset=%v, want b", got, reset)
	}
	if got, again, _ := resume(t, mid); got != "" || again != mid {
		t.Fatalf("nothing new = %q at %+v", got, again)
	}
	writeLive(t, c)
	if got, _, reset = resume(t, mid); got != c || reset {
		t.Fatalf("new live file = %q reset=%v, want c", got, reset)
	}
	// A reader that slept through the close gets both.
	if got, _, _ = resume(t, pos); got != b+c {
		t.Fatalf("late reader = %q, want b and c", got)
	}
	// Rewritten shorter: start over, and say so.
	if got, _, reset = resume(t, Position{Segment: mid.Segment, Offset: 1 << 20}); got != a+b+c || !reset {
		t.Fatalf("misfit = %q reset=%v", got, reset)
	}
}

func TestAutomaticPruneDeletesOnlyWholeExpiredSegments(t *testing.T) {
	withTempDir(t)
	fixedNow(t, segNow)
	big := strings.Repeat("x", 100)
	gone := addSegment(t, daysAgo(31), event("gone", daysAgo(33)))
	partly := addSegment(t, daysAgo(29), event("expired-with-young", daysAgo(31))+event("young", daysAgo(29)))
	writeLive(t, event("live"+big, segNow))
	if n := pruneEventLog(0, daysAgo(30), false); n != 1 {
		t.Fatalf("removed %d, want 1", n)
	}
	if _, err := os.Stat(gone); !os.IsNotExist(err) {
		t.Error("the expired segment is still there")
	}
	if b, _ := os.ReadFile(partly); strings.Count(string(b), "\n") != 2 {
		t.Errorf("a segment with young records was rewritten: %s", b)
	}
	// The explicit prune also takes the expired record out of the other one.
	if n, err := PruneExpired(30); err != nil || n != 1 {
		t.Fatalf("explicit prune removed %d, %v; want 1", n, err)
	}
	if got := readLog(t, time.Time{}); strings.Contains(got, "expired-with-young") || strings.Count(got, "\n") != 2 {
		t.Errorf("after the explicit prune:\n%s", got)
	}
}

func TestAutomaticPruneKeepsExpiredSegmentsUnderTheTarget(t *testing.T) {
	withTempDir(t)
	fixedNow(t, segNow)
	addSegment(t, daysAgo(90), event("a", daysAgo(91)))
	if n := pruneEventLog(1<<20, daysAgo(30), false); n != 0 {
		t.Fatalf("removed %d from a log under the target", n)
	}
}

func TestAutomaticPruneTrimsALogFromBeforeSegments(t *testing.T) {
	withTempDir(t)
	fixedNow(t, segNow)
	smallSegments(t, 50)
	young := event("young1", daysAgo(29)) + event("young2", daysAgo(1))
	p := addSegment(t, segNow, event("old", daysAgo(31))+young)
	if n := pruneEventLog(0, daysAgo(30), false); n != 1 {
		t.Fatalf("removed %d, want 1", n)
	}
	if b, _ := os.ReadFile(p); string(b) != young {
		t.Errorf("left = %s", b)
	}
}

func TestNeedsPruneLooksAtTheWholeLog(t *testing.T) {
	withTempDir(t)
	fixedNow(t, segNow)
	sparse := func(p string) {
		if err := os.Truncate(p, EventsCeiling/5); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 5; i++ {
		sparse(addSegment(t, daysAgo(29-i), ""))
	}
	smallSegments(t, EventsCeiling) // these are ordinary segments
	writeLive(t, event("a", segNow))
	if NeedsPrune(30) {
		t.Error("over the ceiling, but no segment has expired")
	}
	sparse(addSegment(t, daysAgo(31), ""))
	if !NeedsPrune(30) {
		t.Error("over the ceiling with an expired segment: a pass is due")
	}
}

func TestRewriteCoversEverySegment(t *testing.T) {
	withTempDir(t)
	addSegment(t, daysAgo(1), event("a", daysAgo(2)))
	writeLive(t, event("b", segNow))
	n, err := LockedRewrite(nil, func(line []byte) ([]byte, bool) {
		return []byte(strings.Replace(string(line), `"schema":2`, `"schema":3`, 1)), true
	})
	if err != nil || n != 2 {
		t.Fatalf("changed %d, %v; want 2", n, err)
	}
	if got := readLog(t, time.Time{}); strings.Count(got, `"schema":3`) != 2 {
		t.Errorf("log = %s", got)
	}
}
