package report

import (
	_ "embed"
	"encoding/json"
	"strings"

	"github.com/promptconduit/cli/internal/share"
)

//go:embed page.html
var pageHTML string

const (
	fontSlot = "__REPORT_FONTS__"
	dataSlot = "__REPORT_DATA__"
)

// pageData is the report as the page reads it.
type pageData struct {
	Report
	Strip         []day `json:"strip"`
	PromptsHidden bool  `json:"prompts_hidden"`
	Sample        bool  `json:"sample,omitempty"`
}

// Page returns the report as one self-contained HTML page. It loads nothing
// from the network.
func Page(rep Report) ([]byte, error) { return page(rep, false) }

func page(rep Report, sample bool) ([]byte, error) {
	// json.Marshal escapes <, > and &, so no text in the report can close the
	// script element that carries it.
	data, err := json.Marshal(pageData{Report: rep, Strip: rep.strip, PromptsHidden: rep.promptsHidden, Sample: sample})
	if err != nil {
		return nil, err
	}
	head, rest, _ := strings.Cut(pageHTML, fontSlot)
	body, tail, _ := strings.Cut(rest, dataSlot)
	return []byte(head + share.FontFaces() + body + string(data) + tail), nil
}
