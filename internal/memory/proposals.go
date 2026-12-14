package memory

// Proposals are candidate entries drafted from past sessions (by
// `promptconduit memory propose`) that wait for a person to approve or reject
// them, the way generated skills do. Nothing joins the store until it is
// approved. A rejected proposal is remembered by its fingerprint so the same
// idea is not proposed again, and a proposal that restates an existing entry
// is flagged as a possible supersede of it instead of becoming a second copy.
//
// Proposals live in one JSON file, Dir/.proposals.json, next to the entries.
// It never leaves the machine: sync only reads the *.md entry files.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/promptconduit/cli/internal/filelock"
)

// ProposalsFile is the name of the proposal queue inside the store directory.
const ProposalsFile = ".proposals.json"

// Proposal states.
const (
	ProposalPending  = "pending"
	ProposalApproved = "approved"
	ProposalRejected = "rejected"
)

// Similarity thresholds (Jaccard over search tokens).
const (
	// A candidate this close to a rejected or pending proposal is dropped.
	repeatSimilarity = 0.8
	// A candidate this close to a live entry is flagged as a possible supersede.
	supersedeSimilarity = 0.5
)

// Proposal is one drafted entry waiting for a decision.
type Proposal struct {
	ID         string  `json:"id"`
	Status     string  `json:"status"`
	Scope      string  `json:"scope"`
	Kind       string  `json:"kind"`
	Date       string  `json:"date"`
	Body       string  `json:"body"`
	Source     string  `json:"source"` // "transcript:<tool>/<session id>"
	SessionID  string  `json:"session_id,omitempty"`
	Repo       string  `json:"repo,omitempty"`
	Why        string  `json:"why,omitempty"`
	Confidence float64 `json:"confidence,omitempty"`
	// Live entries this proposal seems to restate or replace. Approving it
	// supersedes them unless the approver asks for a new entry instead.
	PossibleSupersedes []string `json:"possible_supersedes,omitempty"`
	Private            bool     `json:"private,omitempty"`
	CreatedAt          string   `json:"created_at"`
	DecidedAt          string   `json:"decided_at,omitempty"`
	EntryID            string   `json:"entry_id,omitempty"` // the entry an approval wrote
	Fingerprint        string   `json:"fingerprint"`
}

// Candidate is a drafted entry before it is checked and queued.
type Candidate struct {
	Scope      string
	Kind       string
	Date       string
	Body       string
	Source     string
	SessionID  string
	Repo       string
	Why        string
	Confidence float64
	Supersedes []string // ids the drafter thinks this replaces
	Private    bool
}

// ProposalSkip is a candidate that was not queued, and why.
type ProposalSkip struct {
	Body   string `json:"body"`
	Reason string `json:"reason"`
}

// ProposalCounts sums the queue by state.
type ProposalCounts struct {
	Pending  int `json:"pending"`
	Approved int `json:"approved"`
	Rejected int `json:"rejected"`
}

type proposalFile struct {
	Proposals []Proposal `json:"proposals"`
	// Transcript file hashes already read by propose → RFC 3339 time.
	Analyzed map[string]string `json:"analyzed,omitempty"`
}

// ErrProposalNotFound is returned when no proposal has the given id.
var ErrProposalNotFound = errors.New("no memory proposal with that id")

// Fingerprint is a stable key for an entry's meaning: its sorted, distinct
// search tokens, hashed. Rewording that only changes stopwords, case,
// punctuation or plurals keeps the same fingerprint.
func Fingerprint(body string) string {
	set := tokenSet(body)
	toks := make([]string, 0, len(set))
	for t := range set {
		toks = append(toks, t)
	}
	sort.Strings(toks)
	sum := sha256.Sum256([]byte(strings.Join(toks, " ")))
	return hex.EncodeToString(sum[:8])
}

func tokenSet(text string) map[string]bool {
	m := map[string]bool{}
	for _, t := range tokenize(text) {
		m[t] = true
	}
	return m
}

func jaccard(a, b map[string]bool) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	inter := 0
	for t := range a {
		if b[t] {
			inter++
		}
	}
	return float64(inter) / float64(len(a)+len(b)-inter)
}

// ---- file ----

func (s *Store) proposalsPath() string { return filepath.Join(s.Dir, ProposalsFile) }

// withProposals runs fn on the queue under an exclusive lock and saves it
// when fn returns save=true.
func (s *Store) withProposals(fn func(pf *proposalFile) (save bool, err error)) error {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	release, ok := filelock.Exclusive(s.proposalsPath()+".lock", 5*time.Second)
	defer release()
	if !ok {
		return errors.New("the memory proposal queue is busy; try again")
	}
	pf, err := s.readProposals()
	if err != nil {
		return err
	}
	save, err := fn(&pf)
	if err != nil || !save {
		return err
	}
	return s.writeProposals(pf)
}

func (s *Store) readProposals() (proposalFile, error) {
	var pf proposalFile
	b, err := os.ReadFile(s.proposalsPath())
	if errors.Is(err, os.ErrNotExist) {
		return pf, nil
	}
	if err != nil {
		return pf, err
	}
	if err := json.Unmarshal(b, &pf); err != nil {
		return proposalFile{}, fmt.Errorf("reading %s: %w", ProposalsFile, err)
	}
	return pf, nil
}

func (s *Store) writeProposals(pf proposalFile) error {
	b, err := json.MarshalIndent(pf, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.Dir, ".tmp-proposals-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), s.proposalsPath())
}

// ---- analyzed transcripts ----

// Analyzed reports which of the given transcript hashes propose already read.
func (s *Store) Analyzed() (map[string]bool, error) {
	pf, err := s.readProposals()
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for h := range pf.Analyzed {
		out[h] = true
	}
	return out, nil
}

// MarkAnalyzed records transcript hashes as read.
func (s *Store) MarkAnalyzed(hashes []string) error {
	return s.withProposals(func(pf *proposalFile) (bool, error) {
		if pf.Analyzed == nil {
			pf.Analyzed = map[string]string{}
		}
		now := s.now().UTC().Format(time.RFC3339)
		for _, h := range hashes {
			if h != "" {
				pf.Analyzed[h] = now
			}
		}
		return true, nil
	})
}

// ---- queue ----

// Propose checks each candidate and queues the ones that pass. A candidate is
// skipped when it is invalid, matches the deny list, carries a street
// address, already exists as an entry, or repeats a pending or rejected
// proposal. One that restates a live entry is queued with that entry in
// PossibleSupersedes.
func (s *Store) Propose(cands []Candidate) (added []Proposal, skipped []ProposalSkip, err error) {
	live, err := s.List(Filter{})
	if err != nil {
		return nil, nil, err
	}
	liveIDs := map[string]bool{}
	liveToks := make([]map[string]bool, len(live))
	liveFP := map[string]string{}
	for i, e := range live {
		liveIDs[e.ID] = true
		liveToks[i] = tokenSet(e.Body)
		liveFP[Fingerprint(e.Body)] = e.ID
	}
	err = s.withProposals(func(pf *proposalFile) (bool, error) {
		now := s.now()
		for _, c := range cands {
			p, why := s.checkCandidate(c, now)
			if why != "" {
				skipped = append(skipped, ProposalSkip{Body: c.Body, Reason: why})
				continue
			}
			if id, ok := liveFP[p.Fingerprint]; ok {
				skipped = append(skipped, ProposalSkip{Body: p.Body, Reason: "already remembered as " + id})
				continue
			}
			toks := tokenSet(p.Body)
			if why := repeatOf(pf.Proposals, added, p, toks); why != "" {
				skipped = append(skipped, ProposalSkip{Body: p.Body, Reason: why})
				continue
			}
			sup := map[string]bool{}
			for _, id := range c.Supersedes {
				id = strings.ToUpper(strings.TrimSpace(id))
				if liveIDs[id] {
					sup[id] = true
				}
			}
			for i, e := range live {
				if jaccard(toks, liveToks[i]) >= supersedeSimilarity {
					sup[e.ID] = true
				}
			}
			for id := range sup {
				p.PossibleSupersedes = append(p.PossibleSupersedes, id)
			}
			sort.Strings(p.PossibleSupersedes)
			added = append(added, p)
		}
		pf.Proposals = append(pf.Proposals, added...)
		return len(added) > 0, nil
	})
	return added, skipped, err
}

// checkCandidate normalizes c into a pending proposal, or says why it can't be one.
func (s *Store) checkCandidate(c Candidate, now time.Time) (Proposal, string) {
	p := Proposal{
		Status:     ProposalPending,
		Scope:      strings.ToLower(strings.TrimSpace(c.Scope)),
		Kind:       strings.ToLower(strings.TrimSpace(c.Kind)),
		Date:       strings.TrimSpace(c.Date),
		Body:       strings.TrimSpace(c.Body),
		Source:     strings.TrimSpace(c.Source),
		SessionID:  c.SessionID,
		Repo:       c.Repo,
		Why:        strings.TrimSpace(c.Why),
		Confidence: c.Confidence,
		Private:    c.Private,
	}
	if p.Scope == "" {
		p.Scope = ScopePortfolio
	}
	if p.Kind == "" {
		p.Kind = KindFact
	}
	if p.Date == "" {
		p.Date = now.Format("2006-01-02")
	}
	switch {
	case p.Body == "":
		return p, "empty text"
	case len(p.Body) > MaxBodyLen:
		return p, "text too long"
	case !scopeRe.MatchString(p.Scope):
		return p, fmt.Sprintf("bad scope %q", p.Scope)
	case !ValidKind(p.Kind):
		return p, fmt.Sprintf("bad kind %q", p.Kind)
	}
	if _, err := time.Parse("2006-01-02", p.Date); err != nil {
		return p, fmt.Sprintf("bad date %q", p.Date)
	}
	if err := s.checkDeny(p.Body + "\n" + p.Source + "\n" + p.Why); err != nil {
		if errors.Is(err, ErrDenied) {
			return p, "deny list"
		}
		return p, err.Error()
	}
	if LooksLikeStreetAddress(p.Body + "\n" + p.Why) {
		return p, "looks like a street address"
	}
	if p.Confidence < 0 {
		p.Confidence = 0
	} else if p.Confidence > 1 {
		p.Confidence = 1
	}
	p.ID = NewID(now)
	p.CreatedAt = now.UTC().Format(time.RFC3339)
	p.Fingerprint = Fingerprint(p.Body)
	return p, ""
}

// repeatOf says why p repeats an earlier proposal ("" when it doesn't).
func repeatOf(existing, batch []Proposal, p Proposal, toks map[string]bool) string {
	check := func(q Proposal) string {
		if q.Status == ProposalApproved {
			return "" // approved ones are entries now; the entry check covers them
		}
		if q.Fingerprint == p.Fingerprint || jaccard(toks, tokenSet(q.Body)) >= repeatSimilarity {
			if q.Status == ProposalRejected {
				return "rejected before (" + q.ID + ")"
			}
			return "already proposed (" + q.ID + ")"
		}
		return ""
	}
	for _, q := range existing {
		if why := check(q); why != "" {
			return why
		}
	}
	for _, q := range batch {
		if why := check(q); why != "" {
			return why
		}
	}
	return ""
}

// Proposals returns proposals in status ("" = all), newest first.
func (s *Store) Proposals(status string) ([]Proposal, error) {
	pf, err := s.readProposals()
	if err != nil {
		return nil, err
	}
	var out []Proposal
	for i := len(pf.Proposals) - 1; i >= 0; i-- {
		p := pf.Proposals[i]
		if status == "" || p.Status == status {
			out = append(out, p)
		}
	}
	return out, nil
}

// CountProposals sums the queue by state.
func (s *Store) CountProposals() (ProposalCounts, error) {
	var c ProposalCounts
	pf, err := s.readProposals()
	if err != nil {
		return c, err
	}
	for _, p := range pf.Proposals {
		switch p.Status {
		case ProposalPending:
			c.Pending++
		case ProposalApproved:
			c.Approved++
		case ProposalRejected:
			c.Rejected++
		}
	}
	return c, nil
}

// GetProposal reads one proposal by id (case-insensitive).
func (s *Store) GetProposal(id string) (Proposal, error) {
	pf, err := s.readProposals()
	if err != nil {
		return Proposal{}, err
	}
	i := findProposal(pf.Proposals, id)
	if i < 0 {
		return Proposal{}, fmt.Errorf("%w: %s", ErrProposalNotFound, strings.TrimSpace(id))
	}
	return pf.Proposals[i], nil
}

func findProposal(ps []Proposal, id string) int {
	id = strings.ToUpper(strings.TrimSpace(id))
	for i := range ps {
		if ps[i].ID == id {
			return i
		}
	}
	return -1
}

// ApproveOptions change a proposal as it is approved. Empty fields keep the
// proposal's own values.
type ApproveOptions struct {
	Body    string
	Scope   string
	Kind    string
	Private bool
	// AsNew writes a separate entry instead of superseding the entries in
	// PossibleSupersedes.
	AsNew bool
}

// ApproveProposal writes a pending proposal as an entry (Source = the
// session it came from) and marks it approved. Unless opts.AsNew, the new
// entry supersedes the live entries the proposal was flagged against.
func (s *Store) ApproveProposal(id string, opts ApproveOptions) (Entry, Proposal, error) {
	var entry Entry
	var out Proposal
	err := s.withProposals(func(pf *proposalFile) (bool, error) {
		i := findProposal(pf.Proposals, id)
		if i < 0 {
			return false, fmt.Errorf("%w: %s", ErrProposalNotFound, strings.TrimSpace(id))
		}
		p := pf.Proposals[i]
		if p.Status != ProposalPending {
			return false, fmt.Errorf("proposal %s is already %s", p.ID, p.Status)
		}
		e := Entry{Scope: p.Scope, Kind: p.Kind, Date: p.Date, Source: p.Source, Body: p.Body, Private: p.Private || opts.Private}
		if strings.TrimSpace(opts.Body) != "" {
			e.Body = opts.Body
		}
		if strings.TrimSpace(opts.Scope) != "" {
			e.Scope = opts.Scope
		}
		if strings.TrimSpace(opts.Kind) != "" {
			e.Kind = opts.Kind
		}
		if LooksLikeStreetAddress(e.Body) {
			return false, errors.New("refused: the text looks like it contains a street address")
		}
		if !opts.AsNew {
			for _, old := range p.PossibleSupersedes {
				if cur, err := s.Get(old); err == nil && !cur.Deleted {
					e.Supersedes = append(e.Supersedes, cur.ID)
				}
			}
		}
		written, err := s.Write(e)
		if err != nil {
			return false, err
		}
		p.Status = ProposalApproved
		p.DecidedAt = s.now().UTC().Format(time.RFC3339)
		p.EntryID = written.ID
		pf.Proposals[i] = p
		entry, out = written, p
		return true, nil
	})
	return entry, out, err
}

// RejectProposal marks a pending proposal rejected; the same idea is not
// proposed again.
func (s *Store) RejectProposal(id string) (Proposal, error) {
	var out Proposal
	err := s.withProposals(func(pf *proposalFile) (bool, error) {
		i := findProposal(pf.Proposals, id)
		if i < 0 {
			return false, fmt.Errorf("%w: %s", ErrProposalNotFound, strings.TrimSpace(id))
		}
		p := pf.Proposals[i]
		if p.Status == ProposalRejected {
			out = p
			return false, nil
		}
		if p.Status != ProposalPending {
			return false, fmt.Errorf("proposal %s is already %s", p.ID, p.Status)
		}
		p.Status = ProposalRejected
		p.DecidedAt = s.now().UTC().Format(time.RFC3339)
		pf.Proposals[i] = p
		out = p
		return true, nil
	})
	return out, err
}
