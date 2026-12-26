package transcript

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

var reZone = regexp.MustCompile(`^(.*?)\s*\(UTC([+-]\d{1,2})(?::(\d{2}))?\)$`)

// CursorTime reads the stamp Cursor puts in a prompt, such as
// "Tuesday, Jul 21, 2026, 1:22 AM (UTC-4)", as RFC 3339 in UTC. It returns ""
// when it can't.
func CursorTime(s string) string {
	s = strings.TrimSpace(s)
	loc := time.UTC
	if m := reZone.FindStringSubmatch(s); m != nil {
		h, _ := strconv.Atoi(m[2])
		min, _ := strconv.Atoi(m[3])
		if strings.HasPrefix(m[2], "-") {
			min = -min
		}
		loc = time.FixedZone("", h*3600+min*60)
		s = m[1]
	} else {
		s = strings.TrimSpace(strings.TrimSuffix(s, "(UTC)"))
	}
	t, err := time.ParseInLocation("Monday, Jan 2, 2006, 3:04 PM", s, loc)
	if err != nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
