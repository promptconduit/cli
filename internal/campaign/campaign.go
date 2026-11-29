// Package campaign carries the campaign a user installed the CLI under to the
// browser sign-in, so a sign-up that starts in the terminal is credited to the
// link that brought the user, the same way a web sign-up is.
//
// The website's copied install command can carry PC_CAMPAIGN=<source>/<campaign>
// (only when the visit came from a campaign link). The installer saves that value
// to <config dir>/campaign, and `promptconduit login` adds it to the sign-in
// page URL as utm_source / utm_campaign. Nothing is stored or added without a
// campaign. The value is never sent anywhere else, and it is ignored after
// MaxAge.
package campaign

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// EnvVar is the variable the install command sets.
const EnvVar = "PC_CAMPAIGN"

// FileName is the file in the CLI config directory that holds the saved value.
const FileName = "campaign"

// MaxAge is how long a saved campaign stays valid after install.
const MaxAge = 30 * 24 * time.Hour

// slug matches the platform's rule for utm_* values.
var slug = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)

// Campaign is the landing attribution of an install.
type Campaign struct {
	Source   string
	Campaign string
}

// Parse reads "<source>/<campaign>". It returns false for anything else.
func Parse(s string) (Campaign, bool) {
	src, name, ok := strings.Cut(strings.TrimSpace(s), "/")
	if !ok || !slug.MatchString(src) || !slug.MatchString(name) {
		return Campaign{}, false
	}
	return Campaign{Source: src, Campaign: name}, true
}

// Load returns the campaign from PC_CAMPAIGN, or else from the file the
// installer saved in configDir, if that file is younger than MaxAge.
func Load(configDir string, now time.Time) (Campaign, bool) {
	if v := os.Getenv(EnvVar); v != "" {
		return Parse(v)
	}
	if configDir == "" {
		return Campaign{}, false
	}
	path := filepath.Join(configDir, FileName)
	info, err := os.Stat(path)
	if err != nil || now.Sub(info.ModTime()) > MaxAge {
		return Campaign{}, false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return Campaign{}, false
	}
	return Parse(string(b))
}

// Params returns the utm_* values for a checkout request; nil without a campaign.
func (c Campaign) Params() map[string]string {
	if c.Campaign == "" {
		return nil
	}
	return map[string]string{"utm_source": c.Source, "utm_campaign": c.Campaign}
}

// AddToURL adds utm_source and utm_campaign to raw. It returns raw unchanged
// when the campaign is empty, raw does not parse, or raw already has a campaign.
func (c Campaign) AddToURL(raw string) string {
	if c.Campaign == "" {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return raw
	}
	q := u.Query()
	if q.Get("utm_campaign") != "" {
		return raw
	}
	q.Set("utm_source", c.Source)
	q.Set("utm_campaign", c.Campaign)
	u.RawQuery = q.Encode()
	return u.String()
}
