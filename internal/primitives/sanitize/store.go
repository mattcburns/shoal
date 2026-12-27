// SPDX-License-Identifier: AGPL-3.0-or-later

package sanitize

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

var ErrNotFound = errors.New("sanitization certificate not found")

type Store struct {
	dir   string
	mu    sync.RWMutex
	certs map[string]Certificate
}

func NewStore(dir string) (*Store, error) {
	dir = strings.TrimSpace(dir)
	if dir != "" {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, fmt.Errorf("sanitize store: mkdir %s: %w", dir, err)
		}
	}
	st := &Store{
		dir:   dir,
		certs: make(map[string]Certificate),
	}
	st.loadAll()
	return st, nil
}

func (s *Store) Save(c Certificate) (Certificate, error) {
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
	if s.dir != "" {
		raw, err := json.MarshalIndent(c, "", "  ")
		if err != nil {
			return Certificate{}, err
		}
		raw = append(raw, '\n')
		dst := filepath.Join(s.dir, c.CertID+".json")
		tmp, err := os.CreateTemp(s.dir, ".san-*.tmp")
		if err != nil {
			return Certificate{}, err
		}
		tmpName := tmp.Name()
		if _, err := tmp.Write(raw); err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
			return Certificate{}, err
		}
		if err := tmp.Sync(); err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
			return Certificate{}, err
		}
		if err := tmp.Close(); err != nil {
			_ = os.Remove(tmpName)
			return Certificate{}, err
		}
		if err := os.Rename(tmpName, dst); err != nil {
			_ = os.Remove(tmpName)
			return Certificate{}, err
		}
	}
	s.mu.Lock()
	s.certs[c.CertID] = c
	s.mu.Unlock()
	return c, nil
}

func (s *Store) List(deviceID, jobID string) []Certificate {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Certificate
	for _, c := range s.certs {
		if deviceID != "" && c.Device.DeviceID != deviceID {
			continue
		}
		if jobID != "" && c.JobID != jobID {
			continue
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CompletedAt.After(out[j].CompletedAt) })
	return out
}

func (s *Store) Get(id string) (Certificate, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	c, ok := s.certs[strings.TrimSpace(id)]
	if !ok {
		return Certificate{}, fmt.Errorf("%w: %q", ErrNotFound, id)
	}
	return c, nil
}

func (s *Store) loadAll() {
	if s.dir == "" {
		return
	}
	ents, err := os.ReadDir(s.dir)
	if err != nil {
		return
	}
	for _, ent := range ents {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(s.dir, ent.Name()))
		if err != nil {
			continue
		}
		var c Certificate
		if json.Unmarshal(raw, &c) == nil && c.CertID != "" {
			s.certs[c.CertID] = c
		}
	}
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
