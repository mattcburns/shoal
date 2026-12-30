// SPDX-License-Identifier: AGPL-3.0-or-later

package sanitize

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mattcburns/shoal/internal/common/sqlite"
)

var ErrNotFound = errors.New("sanitization certificate not found")

type Store struct {
	db    *sqlite.DB
	mu    sync.RWMutex
	certs map[string]Certificate
}

func NewStore() *Store {
	return &Store{certs: make(map[string]Certificate)}
}

func NewSQLiteStore(db *sqlite.DB) (*Store, error) {
	if db == nil || db.Writer() == nil || db.Reader() == nil {
		return nil, fmt.Errorf("sanitize store: sqlite database is required")
	}
	st := NewStore()
	st.db = db
	if err := st.loadSQLite(context.Background()); err != nil {
		return nil, err
	}
	return st, nil
}

type CertListQuery struct {
	DeviceID string
	JobID    string
	Limit    int
	Cursor   string
}

type CertPage struct {
	Certificates []Certificate
	NextCursor   string
}

func (s *Store) Save(ctx context.Context, c Certificate) (Certificate, error) {
	if strings.TrimSpace(c.CertID) == "" {
		var buf [8]byte
		_, _ = rand.Read(buf[:])
		c.CertID = "san_" + hex.EncodeToString(buf[:])
	}
	if strings.TrimSpace(c.Standard) == "" {
		c.Standard = "NIST SP 800-88 Rev. 1/2 Appendix G"
	}
	if c.CompletedAt.IsZero() {
		c.CompletedAt = time.Now().UTC()
	}
	if err := s.persist(ctx, c); err != nil {
		return Certificate{}, err
	}
	if s.db == nil {
		s.mu.Lock()
		s.certs[c.CertID] = c
		s.mu.Unlock()
	}
	return c, nil
}

func (s *Store) List(ctx context.Context, deviceID, jobID string) []Certificate {
	page, err := s.ListPage(ctx, CertListQuery{DeviceID: deviceID, JobID: jobID, Limit: sqlite.MaxPageLimit})
	if err != nil {
		return nil
	}
	out := page.Certificates
	for page.NextCursor != "" {
		page, err = s.ListPage(ctx, CertListQuery{DeviceID: deviceID, JobID: jobID, Limit: sqlite.MaxPageLimit, Cursor: page.NextCursor})
		if err != nil {
			break
		}
		out = append(out, page.Certificates...)
	}
	return out
}

func (s *Store) ListPage(ctx context.Context, q CertListQuery) (CertPage, error) {
	if s.db != nil {
		return s.listPageSQL(ctx, q)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Certificate
	for _, c := range s.certs {
		if q.DeviceID != "" && c.Device.DeviceID != q.DeviceID {
			continue
		}
		if q.JobID != "" && c.JobID != q.JobID {
			continue
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CompletedAt.Equal(out[j].CompletedAt) {
			return out[i].CertID > out[j].CertID
		}
		return out[i].CompletedAt.After(out[j].CompletedAt)
	})
	return pageCerts(out, q)
}

func (s *Store) Get(ctx context.Context, id string) (Certificate, error) {
	id = strings.TrimSpace(id)
	if s.db != nil {
		return s.getSQL(ctx, id)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	c, ok := s.certs[id]
	if !ok {
		return Certificate{}, fmt.Errorf("%w: %q", ErrNotFound, id)
	}
	return c, nil
}

func (s *Store) persist(ctx context.Context, c Certificate) error {
	if s.db == nil {
		return nil
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	_, err = s.db.Writer().ExecContext(ctx, `
		INSERT INTO sanitization_certs (cert_id, device_id, job_id, completed_at, data_json) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(cert_id) DO UPDATE SET device_id = excluded.device_id, job_id = excluded.job_id, completed_at = excluded.completed_at, data_json = excluded.data_json
	`, c.CertID, nullIfEmpty(c.Device.DeviceID), nullIfEmpty(c.JobID), sqlite.FormatTimestamp(c.CompletedAt), string(raw))
	return err
}

func (s *Store) loadSQLite(context.Context) error {
	return nil
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func RenderMarkdown(c Certificate) string {
	var b strings.Builder
	b.WriteString("# Certificate of Sanitization\n\n")
	if len(c.Warnings) > 0 {
		b.WriteString("> **WARNING**\n")
		for _, w := range c.Warnings {
			fmt.Fprintf(&b, "> - %s\n", w)
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "- **Certificate ID:** `%s`\n", c.CertID)
	fmt.Fprintf(&b, "- **Standard:** %s\n", c.Standard)
	fmt.Fprintf(&b, "- **Result:** %s\n", map[bool]string{true: "PASSED", false: "FAILED"}[c.Passed])
	fmt.Fprintf(&b, "- **Level / Plane:** `%s` / `%s`\n", c.Level, c.Plane)
	fmt.Fprintf(&b, "- **Job ID:** `%s`\n", c.JobID)
	fmt.Fprintf(&b, "- **Executing Principal:** `%s`\n", c.Principal)
	fmt.Fprintf(&b, "- **Started (UTC):** %s\n", c.StartedAt.UTC().Format(time.RFC3339))
	fmt.Fprintf(&b, "- **Completed (UTC):** %s\n\n", c.CompletedAt.UTC().Format(time.RFC3339))

	b.WriteString("## Device Identification\n\n")
	fmt.Fprintf(&b, "- **Device ID:** `%s`\n", c.Device.DeviceID)
	fmt.Fprintf(&b, "- **Vendor / Model:** %s %s\n", c.Device.Vendor, c.Device.Model)
	fmt.Fprintf(&b, "- **Serial Number:** `%s`\n", c.Device.Serial)
	if c.Device.AssetID != "" {
		fmt.Fprintf(&b, "- **Asset ID:** `%s`\n", c.Device.AssetID)
	}
	b.WriteString("\n## Media Sanitization & Verification\n\n")
	b.WriteString("| Path | Model | Serial | Bus | Size (Bytes) | Method | Samples Checked | Non-Zero | Passed |\n")
	b.WriteString("|---|---|---|---|---:|---|---:|---:|---|\n")
	for _, m := range c.Media {
		fmt.Fprintf(&b, "| `%s` | %s | `%s` | %s | %d | `%s` | %d | %d | %v |\n",
			m.Path, m.Model, m.Serial, m.BusType, m.SizeBytes, m.Method, m.SamplesChecked, m.NonZeroSamples, m.Passed)
	}
	b.WriteString("\n## Platform Purge State\n\n")
	fmt.Fprintf(&b, "- **Requested:** %v\n", c.Platform.Requested)
	fmt.Fprintf(&b, "- **TPM Cleared:** %v (%s)\n", c.Platform.TPMCleared, c.Platform.TPMDetail)
	fmt.Fprintf(&b, "- **UEFI Reset:** %v (%s)\n", c.Platform.UEFIReset, c.Platform.UEFIDetail)
	fmt.Fprintf(&b, "- **BMC Hygiene Verified:** %v (%s)\n\n", c.Platform.BMCHygienePassed, c.Platform.BMCHygieneSummary)
	b.WriteString("## Cryptographic Signature\n\n")
	if c.Signature != nil {
		fmt.Fprintf(&b, "- **Algorithm:** `%s`\n", c.Signature.Alg)
		fmt.Fprintf(&b, "- **Key ID:** `%s`\n", c.Signature.KeyID)
		fmt.Fprintf(&b, "- **Payload SHA-256:** `%s`\n", c.Signature.PayloadSHA256)
		fmt.Fprintf(&b, "- **Signature (base64):** `%s`\n", c.Signature.SigBase64)
	} else {
		b.WriteString("- *Unsigned (receipt signing disabled).*\n")
	}
	return b.String()
}
