// SPDX-License-Identifier: AGPL-3.0-or-later

// Package guidance manages agent- and operator-editable Markdown knowledge
// files (hardware quirks and proven runbooks) for in-context agent guidance.
package guidance

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	KindQuirk   = "quirk"
	KindRunbook = "runbook"
)

// Entry represents one stored guidance document in ~/.shoal/knowledge/{quirks,runbooks}/.
type Entry struct {
	ID              string    `json:"id"`
	Kind            string    `json:"kind"` // "quirk" | "runbook"
	Title           string    `json:"title,omitempty"`
	Tags            []string  `json:"tags"`
	VerifiedCount   int       `json:"verified_count"`
	LastVerifiedJob string    `json:"last_verified_job,omitempty"`
	Outdated        bool      `json:"outdated,omitempty"`
	OutdatedNote    string    `json:"outdated_note,omitempty"`
	UpdatedAt       time.Time `json:"updated_at"`
	Body            string    `json:"body"`
}

var (
	slugRe       = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,79}$`)
	secretLeakRe = regexp.MustCompile(`(?i)(-----BEGIN [A-Z ]*PRIVATE KEY-----|authorization:\s*bearer\s+\S+|bmc_password\s*[:=]\s*\S+|password\s*[:=]\s*["']?[^\s"'{}]{4,})`)
)

// feedbackOverride is persisted in knowledge/.feedback.json for Layer 1 read-only entries.
type feedbackOverride struct {
	VerifiedCount   int       `json:"verified_count"`
	LastVerifiedJob string    `json:"last_verified_job,omitempty"`
	Outdated        bool      `json:"outdated,omitempty"`
	OutdatedNote    string    `json:"outdated_note,omitempty"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// Store manages Markdown guidance documents on disk (Layer 2) merged over an
// optional read-only Layer 1 bundle overlay with a local .feedback.json sidecar.
type Store struct {
	dir      string
	mu       sync.RWMutex
	entries  map[string]Entry            // Layer 2 local entries
	feedback map[string]feedbackOverride // .feedback.json sidecar over Layer 1
	overlay  func() map[string]Entry     // Layer 1 read-only bundle entries
}

// New opens or initializes a Guidance Store under dir.
func New(dir string) (*Store, error) {
	dir = strings.TrimSpace(dir)
	if dir != "" {
		for _, sub := range []string{"quirks", "runbooks"} {
			if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
				return nil, fmt.Errorf("guidance: mkdir %s: %w", sub, err)
			}
		}
	}
	s := &Store{
		dir:      dir,
		entries:  make(map[string]Entry),
		feedback: make(map[string]feedbackOverride),
	}
	if dir != "" {
		if err := s.load(); err != nil {
			return nil, err
		}
		s.loadFeedback()
	}
	return s, nil
}

// SetOverlay attaches a Layer 1 read-only provider (e.g. unextracted bundle store).
func (s *Store) SetOverlay(fn func() map[string]Entry) {
	s.mu.Lock()
	s.overlay = fn
	s.mu.Unlock()
}

// ParseMarkdown parses a Markdown guidance document with YAML-like frontmatter.
func ParseMarkdown(raw string) (Entry, error) { return parseMarkdown(raw) }

// FormatMarkdown renders an Entry into canonical Markdown with frontmatter.
func FormatMarkdown(e Entry) string { return formatMarkdown(e) }

// ContainsSecretLeak reports whether text appears to contain unredacted credentials.
func ContainsSecretLeak(text string) bool {
	checkText := strings.ReplaceAll(text, "{{secret:", "{{placeholder:")
	return secretLeakRe.MatchString(checkText)
}

func (s *Store) loadFeedback() {
	if s.dir == "" {
		return
	}
	raw, err := os.ReadFile(filepath.Join(s.dir, ".feedback.json"))
	if err != nil {
		return
	}
	_ = json.Unmarshal(raw, &s.feedback)
}

func (s *Store) saveFeedbackLocked() error {
	if s.dir == "" {
		return nil
	}
	raw, err := json.MarshalIndent(s.feedback, "", "  ")
	if err != nil {
		return err
	}
	dst := filepath.Join(s.dir, ".feedback.json")
	tmp, err := os.CreateTemp(s.dir, ".feedback-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(append(raw, '\n')); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, dst)
}

func (s *Store) mergedLocked() map[string]Entry {
	out := make(map[string]Entry, len(s.entries))
	if s.overlay != nil {
		for id, e := range s.overlay() {
			if fb, ok := s.feedback[id]; ok {
				e.VerifiedCount = fb.VerifiedCount
				e.LastVerifiedJob = fb.LastVerifiedJob
				e.Outdated = fb.Outdated
				e.OutdatedNote = fb.OutdatedNote
				if !fb.UpdatedAt.IsZero() {
					e.UpdatedAt = fb.UpdatedAt
				}
			}
			out[id] = e
		}
	}
	for id, e := range s.entries {
		out[id] = e
	}
	return out
}

// ListAll returns all guidance entries across Layer 2 (local) and Layer 1 (bundles).
func (s *Store) ListAll() []Entry {
	s.mu.RLock()
	merged := s.mergedLocked()
	s.mu.RUnlock()
	out := make([]Entry, 0, len(merged))
	for _, e := range merged {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (s *Store) load() error {
	for _, pair := range []struct {
		sub  string
		kind string
	}{
		{"quirks", KindQuirk},
		{"runbooks", KindRunbook},
	} {
		folder := filepath.Join(s.dir, pair.sub)
		ents, err := os.ReadDir(folder)
		if err != nil {
			continue
		}
		for _, ent := range ents {
			if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".md") {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(folder, ent.Name()))
			if err != nil {
				continue
			}
			e, err := parseMarkdown(string(raw))
			if err != nil {
				continue
			}
			if e.ID == "" {
				e.ID = strings.TrimSuffix(ent.Name(), ".md")
			}
			if e.Kind == "" {
				e.Kind = pair.kind
			}
			s.entries[e.ID] = e
		}
	}
	return nil
}

// Save validates, scrubs against accidental secret leakage, and persists an Entry.
func (s *Store) Save(e Entry) (Entry, error) {
	e.ID = strings.ToLower(strings.TrimSpace(e.ID))
	if !slugRe.MatchString(e.ID) {
		return Entry{}, fmt.Errorf("guidance: id %q must match %s", e.ID, slugRe.String())
	}
	e.Kind = strings.ToLower(strings.TrimSpace(e.Kind))
	if e.Kind != KindQuirk && e.Kind != KindRunbook {
		return Entry{}, fmt.Errorf("guidance: kind must be %q or %q", KindQuirk, KindRunbook)
	}
	e.Body = strings.TrimSpace(e.Body)
	if e.Body == "" {
		return Entry{}, fmt.Errorf("guidance: markdown body is required")
	}
	// Reject accidental plaintext credential persistence (while allowing {{secret:...}} or $VAR placeholders).
	checkText := strings.ReplaceAll(e.Body, "{{secret:", "{{placeholder:")
	if secretLeakRe.MatchString(checkText) {
		return Entry{}, fmt.Errorf("guidance: body appears to contain unredacted credentials or private keys")
	}
	e.Tags = normalizeTags(e.Tags)
	if e.Title == "" {
		e.Title = extractFirstHeading(e.Body)
	}
	e.UpdatedAt = time.Now().UTC()

	s.mu.Lock()
	if prev, ok := s.entries[e.ID]; ok && e.VerifiedCount == 0 {
		e.VerifiedCount = prev.VerifiedCount
	}
	if e.VerifiedCount <= 0 {
		e.VerifiedCount = 1
	}
	s.entries[e.ID] = e
	err := s.persistLocked(e)
	s.mu.Unlock()
	if err != nil {
		return Entry{}, err
	}
	return e, nil
}

// Get retrieves one guidance entry by ID (Layer 2 local overrides Layer 1 bundle).
func (s *Store) Get(id string) (Entry, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	merged := s.mergedLocked()
	e, ok := merged[strings.ToLower(strings.TrimSpace(id))]
	return e, ok
}

// Feedback updates verification confidence or flags outdated guidance.
// For Layer 1 read-only bundle entries, feedback is persisted to .feedback.json
// without mutating the immutable bundle archive.
func (s *Store) Feedback(id, jobID, outcome, note string) (Entry, error) {
	id = strings.ToLower(strings.TrimSpace(id))
	outcome = strings.ToLower(strings.TrimSpace(outcome))
	if outcome != "helped" && outcome != "outdated" {
		return Entry{}, fmt.Errorf("guidance: outcome must be 'helped' or 'outdated'")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	e, isLocal := s.entries[id]
	if !isLocal {
		merged := s.mergedLocked()
		var ok bool
		e, ok = merged[id]
		if !ok {
			return Entry{}, fmt.Errorf("guidance: entry %q not found", id)
		}
	}
	if outcome == "helped" {
		e.VerifiedCount++
		e.Outdated = false
		e.OutdatedNote = ""
		if jobID != "" {
			e.LastVerifiedJob = jobID
		}
	} else {
		e.Outdated = true
		e.OutdatedNote = strings.TrimSpace(note)
	}
	e.UpdatedAt = time.Now().UTC()
	if isLocal {
		s.entries[id] = e
		if err := s.persistLocked(e); err != nil {
			return Entry{}, err
		}
		return e, nil
	}
	s.feedback[id] = feedbackOverride{
		VerifiedCount:   e.VerifiedCount,
		LastVerifiedJob: e.LastVerifiedJob,
		Outdated:        e.Outdated,
		OutdatedNote:    e.OutdatedNote,
		UpdatedAt:       e.UpdatedAt,
	}
	if err := s.saveFeedbackLocked(); err != nil {
		return Entry{}, err
	}
	return e, nil
}

// Search ranks guidance entries matching query keywords and/or tags.
func (s *Store) Search(query string, tags []string, includeOutdated bool, limit int) []Entry {
	if limit <= 0 {
		limit = 20
	}
	wantTags := normalizeTags(tags)
	terms := strings.Fields(strings.ToLower(strings.TrimSpace(query)))

	s.mu.RLock()
	type scored struct {
		entry Entry
		score int
	}
	var hits []scored
	for _, e := range s.mergedLocked() {
		if e.Outdated && !includeOutdated {
			continue
		}
		score := 0
		tagSet := map[string]bool{}
		for _, t := range e.Tags {
			tagSet[t] = true
		}
		for _, wt := range wantTags {
			if tagSet[wt] {
				score += 10
			} else {
				for et := range tagSet {
					if strings.Contains(et, wt) || strings.Contains(wt, et) {
						score += 4
					}
				}
			}
		}
		haystack := strings.ToLower(e.ID + " " + e.Title + " " + strings.Join(e.Tags, " ") + " " + e.Body)
		allTerms := true
		for _, term := range terms {
			if strings.Contains(haystack, term) {
				score += 5
			} else {
				allTerms = false
			}
		}
		if len(wantTags) > 0 && score == 0 {
			continue
		}
		if len(terms) > 0 && !allTerms && score == 0 {
			continue
		}
		if len(wantTags) == 0 && len(terms) == 0 {
			score = 1
		}
		if score > 0 {
			score += minScoreBonus(e.VerifiedCount)
			hits = append(hits, scored{entry: e, score: score})
		}
	}
	s.mu.RUnlock()

	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		return hits[i].entry.UpdatedAt.After(hits[j].entry.UpdatedAt)
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	out := make([]Entry, len(hits))
	for i, h := range hits {
		out[i] = h.entry
	}
	return out
}

// Match retrieves relevant quirks and runbooks for a server's Redfish hardware fingerprint + job intent.
func (s *Store) Match(fingerprintTags []string, intent string, limit int) []Entry {
	if limit <= 0 {
		limit = 10
	}
	wantTags := normalizeTags(fingerprintTags)
	intentWords := significantWords(intent)

	s.mu.RLock()
	type scored struct {
		entry Entry
		score int
	}
	var hits []scored
	for _, e := range s.mergedLocked() {
		if e.Outdated {
			continue
		}
		score := 0
		for _, et := range e.Tags {
			for _, ft := range wantTags {
				if et == ft {
					score += 12
				}
			}
		}
		haystack := strings.ToLower(e.Title + " " + strings.Join(e.Tags, " ") + " " + e.Body)
		for _, w := range intentWords {
			if strings.Contains(haystack, w) {
				score += 3
			}
		}
		if score > 0 {
			score += minScoreBonus(e.VerifiedCount)
			hits = append(hits, scored{entry: e, score: score})
		}
	}
	s.mu.RUnlock()

	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		return hits[i].entry.ID < hits[j].entry.ID
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	out := make([]Entry, len(hits))
	for i, h := range hits {
		out[i] = h.entry
	}
	return out
}

func minScoreBonus(verifiedCount int) int {
	if verifiedCount <= 0 {
		return 0
	}
	if verifiedCount > 5 {
		return 5
	}
	return verifiedCount
}

func significantWords(s string) []string {
	stop := map[string]bool{
		"the": true, "and": true, "for": true, "with": true, "onto": true,
		"into": true, "from": true, "that": true, "this": true, "server": true, "node": true,
	}
	var out []string
	for _, f := range strings.Fields(strings.ToLower(s)) {
		w := strings.Trim(f, ",.;:()[]\"'")
		if len(w) >= 3 && !stop[w] {
			out = append(out, w)
		}
	}
	return out
}

func (s *Store) persistLocked(e Entry) error {
	if s.dir == "" {
		return nil
	}
	sub := "quirks"
	if e.Kind == KindRunbook {
		sub = "runbooks"
	}
	dst := filepath.Join(s.dir, sub, e.ID+".md")
	raw := []byte(formatMarkdown(e))
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".guidance-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, dst)
}

func formatMarkdown(e Entry) string {
	var b strings.Builder
	b.WriteString("---\n")
	fmt.Fprintf(&b, "id: %s\n", e.ID)
	fmt.Fprintf(&b, "kind: %s\n", e.Kind)
	if e.Title != "" {
		fmt.Fprintf(&b, "title: %s\n", strings.ReplaceAll(e.Title, "\n", " "))
	}
	fmt.Fprintf(&b, "tags: [%s]\n", strings.Join(e.Tags, ", "))
	fmt.Fprintf(&b, "verified_count: %d\n", e.VerifiedCount)
	if e.LastVerifiedJob != "" {
		fmt.Fprintf(&b, "last_verified_job: %s\n", e.LastVerifiedJob)
	}
	if e.Outdated {
		b.WriteString("outdated: true\n")
		if e.OutdatedNote != "" {
			fmt.Fprintf(&b, "outdated_note: %s\n", strings.ReplaceAll(e.OutdatedNote, "\n", " "))
		}
	}
	fmt.Fprintf(&b, "updated_at: %s\n", e.UpdatedAt.UTC().Format(time.RFC3339))
	b.WriteString("---\n")
	b.WriteString(e.Body)
	b.WriteString("\n")
	return b.String()
}

func parseMarkdown(raw string) (Entry, error) {
	var e Entry
	trimmed := strings.TrimLeft(raw, "\r\n")
	if !strings.HasPrefix(trimmed, "---\n") && !strings.HasPrefix(trimmed, "---\r\n") {
		e.Body = strings.TrimSpace(raw)
		e.Title = extractFirstHeading(e.Body)
		return e, nil
	}
	rest := trimmed[3:]
	rest = strings.TrimPrefix(rest, "\r")
	rest = strings.TrimPrefix(rest, "\n")
	endIdx := strings.Index(rest, "\n---")
	if endIdx < 0 {
		return Entry{}, fmt.Errorf("guidance: unclosed frontmatter")
	}
	fm := rest[:endIdx]
	after := rest[endIdx+4:]
	after = strings.TrimPrefix(after, "\r")
	after = strings.TrimPrefix(after, "\n")
	e.Body = strings.TrimSpace(after)

	for _, line := range strings.Split(fm, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(line[:colon]))
		v := strings.TrimSpace(line[colon+1:])
		switch k {
		case "id":
			e.ID = strings.ToLower(v)
		case "kind":
			e.Kind = strings.ToLower(v)
		case "title":
			e.Title = v
		case "tags":
			v = strings.TrimPrefix(strings.TrimSuffix(v, "]"), "[")
			e.Tags = normalizeTags(strings.Split(v, ","))
		case "verified_count":
			e.VerifiedCount, _ = strconv.Atoi(v)
		case "last_verified_job":
			e.LastVerifiedJob = v
		case "outdated":
			e.Outdated = strings.EqualFold(v, "true")
		case "outdated_note":
			e.OutdatedNote = v
		case "updated_at":
			if ts, err := time.Parse(time.RFC3339, v); err == nil {
				e.UpdatedAt = ts.UTC()
			}
		}
	}
	if e.Title == "" {
		e.Title = extractFirstHeading(e.Body)
	}
	return e, nil
}

func extractFirstHeading(body string) string {
	for _, line := range strings.Split(body, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "#") {
			return strings.TrimSpace(strings.TrimLeft(t, "#"))
		}
	}
	return ""
}

func normalizeTags(tags []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, raw := range tags {
		t := strings.ToLower(strings.TrimSpace(raw))
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}
