package skills

import (
	"fmt"
	"path"
	"regexp"
	"strings"
)

// A skill bundle is the markdown the platform returns from a skills export
// (personal or team): a header, then one section per file wrapped in
//
//	<!-- === START .claude/skills/<name>/SKILL.md === -->
//	...file body...
//	<!-- === END .claude/skills/<name>/SKILL.md === -->
//
// The first section is the capped index (.claude/skills/INDEX.md); the rest
// are one SKILL.md per skill.

// IndexPath is where a bundle's index lives, relative to the repo root.
const IndexPath = ".claude/skills/INDEX.md"

// BundleFile is one file of a bundle.
type BundleFile struct {
	// Path is relative to the repo root, always slash-separated.
	Path string
	// Name is the skill name for a SKILL.md, "" for the index.
	Name    string
	Content string
}

var bundleStart = regexp.MustCompile(`(?m)^<!-- === START (\S+) === -->\n`)

// ParseBundle splits a bundle into its files. Only the index and
// .claude/skills/<valid-name>/SKILL.md paths are accepted, so a bundle can
// never write outside the repo's skills folder. A section without its END
// marker, or a path listed twice, is an error rather than a partial result.
func ParseBundle(md string) ([]BundleFile, error) {
	var files []BundleFile
	seen := map[string]bool{}
	rest := md
	for {
		loc := bundleStart.FindStringSubmatchIndex(rest)
		if loc == nil {
			break
		}
		p := rest[loc[2]:loc[3]]
		body := rest[loc[1]:]
		endMarker := "\n<!-- === END " + p + " === -->"
		end := strings.Index(body, endMarker)
		if end < 0 {
			return nil, fmt.Errorf("bundle section %s has no END marker", p)
		}
		name, err := bundlePathName(p)
		if err != nil {
			return nil, err
		}
		if seen[p] {
			return nil, fmt.Errorf("bundle lists %s twice", p)
		}
		seen[p] = true
		files = append(files, BundleFile{Path: p, Name: name, Content: body[:end]})
		rest = body[end+len(endMarker):]
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no files found in skill bundle")
	}
	return files, nil
}

// bundlePathName checks p is the index or a SKILL.md and returns the skill
// name ("" for the index).
func bundlePathName(p string) (string, error) {
	if p == IndexPath {
		return "", nil
	}
	if path.Clean(p) == p && strings.HasPrefix(p, ".claude/skills/") && strings.HasSuffix(p, "/SKILL.md") {
		name := strings.TrimSuffix(strings.TrimPrefix(p, ".claude/skills/"), "/SKILL.md")
		if ValidateName(name) == nil {
			return name, nil
		}
	}
	return "", fmt.Errorf("bundle path %q is not a skills index or SKILL.md", p)
}
