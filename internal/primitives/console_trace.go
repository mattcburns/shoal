// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/common/redact"
	"github.com/mattcburns/shoal/internal/common/sqlite"
)

const defaultConsoleTraceMaxSteps = 256

type ConsoleTraceInput struct {
	Keys         []string `json:"keys,omitempty"`
	TextPreview  string   `json:"text_preview,omitempty"`
	SecretBlobID string   `json:"secret_blob_id,omitempty"`
	SecretBytes  int      `json:"secret_bytes,omitempty"`
	AppendEnter  bool     `json:"append_enter,omitempty"`
	DelayMS      int      `json:"delay_ms,omitempty"`
	Pattern      string   `json:"pattern,omitempty"`
	Target       string   `json:"target,omitempty"`
	Destructive  bool     `json:"destructive,omitempty"`
	Fallback     string   `json:"fallback_reason,omitempty"`
}

type ConsoleTraceDecision struct {
	FallbackPolicy string `json:"fallback_policy,omitempty"`
	RedfishStatus  string `json:"redfish_status,omitempty"`
	Reason         string `json:"reason,omitempty"`
}

type ConsoleTraceStep struct {
	StepSeq             uint64                `json:"step_seq"`
	TS                  time.Time             `json:"ts"`
	EventSeq            uint64                `json:"event_seq,omitempty"`
	Op                  string                `json:"op"`
	Transport           string                `json:"transport,omitempty"`
	AccessMode          string                `json:"access_mode"`
	TerminalMode        string                `json:"terminal_mode,omitempty"`
	Input               *ConsoleTraceInput    `json:"input,omitempty"`
	BeforeScreenHash    string                `json:"before_screen_hash,omitempty"`
	AfterScreenHash     string                `json:"after_screen_hash,omitempty"`
	Changed             bool                  `json:"changed,omitempty"`
	BeforeHighlight     []string              `json:"before_highlight,omitempty"`
	AfterHighlight      []string              `json:"after_highlight,omitempty"`
	Cursor              *ScreenCursor         `json:"cursor,omitempty"`
	ScreenshotBlobID    string                `json:"screenshot_blob_id,omitempty"`
	EphemeralScreenshot bool                  `json:"ephemeral_screenshot,omitempty"`
	BeforeScreenText    string                `json:"before_screen_text,omitempty"`
	AfterScreenText     string                `json:"after_screen_text,omitempty"`
	Decision            *ConsoleTraceDecision `json:"decision,omitempty"`
	Outcome             string                `json:"outcome"`
	ErrorCode           string                `json:"error_code,omitempty"`
	DurationMS          int64                 `json:"duration_ms"`
}

type ConsoleTraceDocument struct {
	JobID          string             `json:"job_id"`
	DeviceID       string             `json:"device_id"`
	VendorProfile  string             `json:"vendor_profile,omitempty"`
	Truncated      bool               `json:"truncated,omitempty"`
	DroppedSteps   uint64             `json:"dropped_steps,omitempty"`
	MaxSteps       int                `json:"max_steps"`
	TotalSteps     uint64             `json:"total_steps"`
	Steps          []ConsoleTraceStep `json:"steps"`
	LatestEventSeq uint64             `json:"latest_event_seq"`
}

type ConsoleTraceQuery struct {
	IncludeScreens bool
	AfterStep      uint64
	Limit          int
}

type ConsoleTraceStore interface {
	AppendConsoleTraceStep(ctx context.Context, jobID string, step ConsoleTraceStep, maxKeep int) error
	ListConsoleTraceSteps(ctx context.Context, jobID string) ([]ConsoleTraceStep, error)
}

type SQLiteConsoleTraceStore struct {
	db *sqlite.DB
}

func NewSQLiteConsoleTraceStore(db *sqlite.DB) (*SQLiteConsoleTraceStore, error) {
	if db == nil || db.Writer() == nil || db.Reader() == nil {
		return nil, fmt.Errorf("primitives: sqlite database is required for console trace store")
	}
	return &SQLiteConsoleTraceStore{db: db}, nil
}

func (s *SQLiteConsoleTraceStore) AppendConsoleTraceStep(ctx context.Context, jobID string, step ConsoleTraceStep, maxKeep int) error {
	raw, err := json.Marshal(step)
	if err != nil {
		return fmt.Errorf("primitives: marshal console trace step: %w", err)
	}
	tx, err := s.db.Writer().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("primitives: begin console trace tx: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT OR REPLACE INTO job_console_traces (job_id, step_seq, ts, data_json)
		VALUES (?, ?, ?, ?)
	`, jobID, step.StepSeq, sqlite.FormatTimestamp(step.TS), string(raw)); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("primitives: insert console trace step: %w", err)
	}
	if maxKeep > 0 {
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM job_console_traces
			WHERE job_id = ? AND step_seq NOT IN (
				SELECT step_seq FROM job_console_traces
				WHERE job_id = ?
				ORDER BY step_seq DESC
				LIMIT ?
			)
		`, jobID, jobID, maxKeep); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("primitives: prune console trace steps: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("primitives: commit console trace step: %w", err)
	}
	return nil
}

func (s *SQLiteConsoleTraceStore) ListConsoleTraceSteps(ctx context.Context, jobID string) ([]ConsoleTraceStep, error) {
	rows, err := s.db.Reader().QueryContext(ctx, `
		SELECT data_json FROM job_console_traces
		WHERE job_id = ?
		ORDER BY step_seq ASC
	`, jobID)
	if err != nil {
		return nil, fmt.Errorf("primitives: list console trace steps: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []ConsoleTraceStep
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, fmt.Errorf("primitives: scan console trace step: %w", err)
		}
		var step ConsoleTraceStep
		if err := json.Unmarshal([]byte(raw), &step); err != nil {
			return nil, fmt.Errorf("primitives: decode console trace step: %w", err)
		}
		out = append(out, step)
	}
	return out, rows.Err()
}

type consoleTraceRing struct {
	nextSeq uint64
	dropped uint64
	steps   []ConsoleTraceStep
}

func (k *Kernel) traceMaxSteps() int {
	if k.consoleTraceMaxSteps <= 0 {
		return defaultConsoleTraceMaxSteps
	}
	return k.consoleTraceMaxSteps
}

func (k *Kernel) recordConsoleTraceStep(ctx context.Context, jobID string, step ConsoleTraceStep) {
	if strings.TrimSpace(jobID) == "" {
		return
	}
	if step.TS.IsZero() {
		step.TS = time.Now().UTC()
	}
	if step.Input != nil && step.Input.TextPreview != "" {
		step.Input.TextPreview = redact.Text(step.Input.TextPreview)
	}
	maxKeep := k.traceMaxSteps()

	k.mu.Lock()
	if k.consoleTraces == nil {
		k.consoleTraces = make(map[string]*consoleTraceRing)
	}
	ring := k.consoleTraces[jobID]
	if ring == nil {
		ring = &consoleTraceRing{}
		k.consoleTraces[jobID] = ring
	}
	ring.nextSeq++
	step.StepSeq = ring.nextSeq
	ring.steps = append(ring.steps, step)
	if len(ring.steps) > maxKeep {
		excess := len(ring.steps) - maxKeep
		ring.steps = append([]ConsoleTraceStep(nil), ring.steps[excess:]...)
		if excess > 0 {
			ring.dropped += uint64(excess)
		}
	}
	persist := k.consoleTraceStore != nil && !strings.EqualFold(k.storageProfile, "switch")
	store := k.consoleTraceStore
	k.mu.Unlock()

	if persist {
		_ = store.AppendConsoleTraceStep(ctx, jobID, step, maxKeep)
	}
}

func (k *Kernel) ConsoleTrace(ctx context.Context, jobID string, q ConsoleTraceQuery) (ConsoleTraceDocument, error) {
	if err := k.AuthorizeJob(ctx, jobID); err != nil {
		return ConsoleTraceDocument{}, err
	}
	j, err := k.lookupJob(jobID)
	if err != nil {
		return ConsoleTraceDocument{}, err
	}
	maxKeep := k.traceMaxSteps()

	k.mu.Lock()
	ring := k.consoleTraces[j.ID]
	var steps []ConsoleTraceStep
	var dropped uint64
	var total uint64
	if ring != nil {
		steps = make([]ConsoleTraceStep, len(ring.steps))
		copy(steps, ring.steps)
		dropped = ring.dropped
		total = ring.nextSeq
	}
	store := k.consoleTraceStore
	allowStore := store != nil && !strings.EqualFold(k.storageProfile, "switch")
	k.mu.Unlock()

	if len(steps) == 0 && allowStore {
		loaded, lerr := store.ListConsoleTraceSteps(ctx, j.ID)
		if lerr != nil {
			return ConsoleTraceDocument{}, lerr
		}
		steps = loaded
		if len(steps) > 0 {
			total = steps[len(steps)-1].StepSeq
			if total > uint64(len(steps)) {
				dropped = total - uint64(len(steps))
			}
		}
	}

	filtered := make([]ConsoleTraceStep, 0, len(steps))
	for _, st := range steps {
		if q.AfterStep > 0 && st.StepSeq <= q.AfterStep {
			continue
		}
		if !q.IncludeScreens {
			st.BeforeScreenText = ""
			st.AfterScreenText = ""
		}
		filtered = append(filtered, st)
		if q.Limit > 0 && len(filtered) >= q.Limit {
			break
		}
	}

	return ConsoleTraceDocument{
		JobID:          j.ID,
		DeviceID:       j.DeviceID,
		VendorProfile:  jobVendorID(j),
		Truncated:      dropped > 0,
		DroppedSteps:   dropped,
		MaxSteps:       maxKeep,
		TotalSteps:     total,
		Steps:          filtered,
		LatestEventSeq: k.events.LatestSeq(),
	}, nil
}

func RenderConsoleTraceMarkdown(doc ConsoleTraceDocument) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Console Menu Trace — %s (%s)\n", doc.JobID, doc.DeviceID)
	fmt.Fprintf(&b, "- **Vendor Profile:** `%s` · **Steps:** %d (truncated: %t)\n\n", doc.VendorProfile, len(doc.Steps), doc.Truncated)
	b.WriteString("| # | Op | Access | Mode | Input | Hash (before -> after) | Highlight | Outcome | ms |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|---|\n")
	for _, st := range doc.Steps {
		mode := st.TerminalMode
		if mode == "" {
			mode = "-"
		}
		inp := formatTraceInput(st.Input)
		hashCol := "-"
		switch {
		case st.BeforeScreenHash != "" && st.AfterScreenHash != "":
			tag := ""
			if st.Changed {
				tag = " (changed)"
			}
			hashCol = fmt.Sprintf("`%s -> %s`%s", shortHash(st.BeforeScreenHash), shortHash(st.AfterScreenHash), tag)
		case st.AfterScreenHash != "":
			hashCol = "`" + shortHash(st.AfterScreenHash) + "`"
		case st.BeforeScreenHash != "":
			hashCol = "`" + shortHash(st.BeforeScreenHash) + "`"
		}
		hl := "-"
		if len(st.AfterHighlight) > 0 {
			hl = "`" + strings.Join(st.AfterHighlight, ", ") + "`"
		} else if len(st.BeforeHighlight) > 0 {
			hl = "`" + strings.Join(st.BeforeHighlight, ", ") + "`"
		}
		outcome := st.Outcome
		if st.ErrorCode != "" {
			outcome += " (" + st.ErrorCode + ")"
		}
		fmt.Fprintf(&b, "| %d | %s | %s | %s | %s | %s | %s | %s | %d |\n",
			st.StepSeq, st.Op, st.AccessMode, mode, inp, hashCol, hl, outcome, st.DurationMS)
	}
	return b.String()
}

func formatTraceInput(in *ConsoleTraceInput) string {
	if in == nil {
		return "-"
	}
	var parts []string
	if len(in.Keys) > 0 {
		parts = append(parts, "keys=["+strings.Join(in.Keys, ",")+"]")
	}
	if in.SecretBlobID != "" {
		parts = append(parts, fmt.Sprintf("secret_blob_id=%s (%dB)", in.SecretBlobID, in.SecretBytes))
	}
	if in.TextPreview != "" {
		parts = append(parts, "text="+in.TextPreview)
	}
	if in.Pattern != "" {
		parts = append(parts, "pattern="+in.Pattern)
	}
	if in.Target != "" {
		parts = append(parts, "target="+in.Target)
	}
	if in.Destructive {
		parts = append(parts, "destructive=true")
	}
	if in.Fallback != "" {
		parts = append(parts, "fallback="+in.Fallback)
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, " ")
}

func shortHash(h string) string {
	if len(h) > 8 {
		return h[:8]
	}
	return h
}

func highlightTexts(regions []HighlightedRegion) []string {
	if len(regions) == 0 {
		return nil
	}
	out := make([]string, 0, len(regions))
	for _, r := range regions {
		if t := strings.TrimSpace(r.Text); t != "" {
			out = append(out, t)
		}
	}
	return out
}
