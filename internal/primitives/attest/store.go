// SPDX-License-Identifier: AGPL-3.0-or-later

package attest

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	ErrNotFound   = errors.New("attest: not found")
	ErrValidation = errors.New("attest: validation failed")
	policyIDRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,63}$`)
)

type Store struct {
	policiesDir string
	receiptsDir string
	mu          sync.RWMutex
	policies    map[string]Policy
	receipts    map[string]Receipt
}

func NewStore(policiesDir, receiptsDir string) (*Store, error) {
	policiesDir = strings.TrimSpace(policiesDir)
	receiptsDir = strings.TrimSpace(receiptsDir)
	if policiesDir != "" {
		if err := os.MkdirAll(policiesDir, 0o750); err != nil {
			return nil, fmt.Errorf("attest store: mkdir policies %s: %w", policiesDir, err)
		}
	}
	if receiptsDir != "" {
		if err := os.MkdirAll(receiptsDir, 0o750); err != nil {
			return nil, fmt.Errorf("attest store: mkdir receipts %s: %w", receiptsDir, err)
		}
	}
	st := &Store{
		policiesDir: policiesDir,
		receiptsDir: receiptsDir,
		policies:    make(map[string]Policy),
		receipts:    make(map[string]Receipt),
	}
	st.loadPolicies()
	st.loadReceipts()
	return st, nil
}

func (s *Store) ListPolicies() []Policy {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Policy, 0, len(s.policies))
	for _, p := range s.policies {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (s *Store) GetPolicy(id string) (Policy, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.policies[strings.TrimSpace(id)]
	if !ok {
		return Policy{}, fmt.Errorf("%w: policy %q", ErrNotFound, id)
	}
	return p, nil
}

func (s *Store) PutPolicy(p Policy) (Policy, error) {
	p.ID = strings.TrimSpace(p.ID)
	if !policyIDRe.MatchString(p.ID) {
		return Policy{}, fmt.Errorf("%w: policy id %q must match %s", ErrValidation, p.ID, policyIDRe.String())
	}
	p.UpdatedAt = time.Now().UTC()
	if s.policiesDir != "" {
		if err := writeAtomicJSON(filepath.Join(s.policiesDir, p.ID+".json"), p); err != nil {
			return Policy{}, err
		}
	}
	s.mu.Lock()
	s.policies[p.ID] = p
	s.mu.Unlock()
	return p, nil
}

func (s *Store) DeletePolicy(id string) error {
	id = strings.TrimSpace(id)
	if !policyIDRe.MatchString(id) {
		return fmt.Errorf("%w: policy %q", ErrNotFound, id)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.policies[id]
	if !ok {
		return fmt.Errorf("%w: policy %q", ErrNotFound, id)
	}
	if s.policiesDir != "" {
		if root, err := os.OpenRoot(s.policiesDir); err == nil {
			_ = root.Remove(p.ID + ".json")
			_ = root.Close()
		}
	}
	delete(s.policies, id)
	return nil
}

func (s *Store) SaveReceipt(r Receipt) (Receipt, error) {
	if strings.TrimSpace(r.ReceiptID) == "" {
		var buf [8]byte
		_, _ = rand.Read(buf[:])
		r.ReceiptID = "att_" + hex.EncodeToString(buf[:])
	}
	if r.IssuedAt.IsZero() {
		r.IssuedAt = time.Now().UTC()
	}
	if s.receiptsDir != "" {
		if err := writeAtomicJSON(filepath.Join(s.receiptsDir, r.ReceiptID+".json"), r); err != nil {
			return Receipt{}, err
		}
	}
	s.mu.Lock()
	s.receipts[r.ReceiptID] = r
	s.mu.Unlock()
	return r, nil
}

func (s *Store) ListReceipts(deviceID, jobID string) []Receipt {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Receipt
	for _, r := range s.receipts {
		if deviceID != "" && r.DeviceID != deviceID {
			continue
		}
		if jobID != "" && r.JobID != jobID {
			continue
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].IssuedAt.After(out[j].IssuedAt) })
	return out
}

func (s *Store) GetReceipt(id string) (Receipt, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, ok := s.receipts[strings.TrimSpace(id)]
	if !ok {
		return Receipt{}, fmt.Errorf("%w: receipt %q", ErrNotFound, id)
	}
	return r, nil
}

func (s *Store) loadPolicies() {
	if s.policiesDir == "" {
		return
	}
	ents, err := os.ReadDir(s.policiesDir)
	if err != nil {
		return
	}
	for _, ent := range ents {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(s.policiesDir, ent.Name()))
		if err != nil {
			continue
		}
		var p Policy
		if json.Unmarshal(raw, &p) == nil && p.ID != "" {
			s.policies[p.ID] = p
		}
	}
}

func (s *Store) loadReceipts() {
	if s.receiptsDir == "" {
		return
	}
	ents, err := os.ReadDir(s.receiptsDir)
	if err != nil {
		return
	}
	for _, ent := range ents {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(s.receiptsDir, ent.Name()))
		if err != nil {
			continue
		}
		var r Receipt
		if json.Unmarshal(raw, &r) == nil && r.ReceiptID != "" {
			s.receipts[r.ReceiptID] = r
		}
	}
}

func writeAtomicJSON(dst string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, ".attest-*.tmp")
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
	if err := os.Rename(tmpName, dst); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}
