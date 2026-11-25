package jobstore

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mattcburns/shoal/internal/common/models"
)

// FileStore is a cross-platform, JSON-file-backed durable job Store.
// Jobs are stored in <dir>/jobs.json and written atomically via temp file + rename.
type FileStore struct {
	path string
	mu   sync.RWMutex
	jobs map[string]models.Job
}

// NewFileStore opens (or initializes) a durable job store in dir.
func NewFileStore(dir string) (*FileStore, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, fmt.Errorf("jobstore: empty store directory")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("jobstore: mkdir: %w", err)
	}
	fs := &FileStore{
		path: filepath.Join(dir, "jobs.json"),
		jobs: make(map[string]models.Job),
	}
	if err := fs.load(); err != nil {
		return nil, err
	}
	return fs, nil
}

func (f *FileStore) load() error {
	b, err := os.ReadFile(f.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("jobstore: read: %w", err)
	}
	if len(b) == 0 {
		return nil
	}
	var m map[string]models.Job
	if err := json.Unmarshal(b, &m); err != nil {
		return fmt.Errorf("jobstore: decode: %w", err)
	}
	if m == nil {
		m = make(map[string]models.Job)
	}
	f.jobs = m
	return nil
}

func (f *FileStore) persistLocked() error {
	data, err := json.MarshalIndent(f.jobs, "", "  ")
	if err != nil {
		return fmt.Errorf("jobstore: encode: %w", err)
	}
	dir := filepath.Dir(f.path)
	tmp, err := os.CreateTemp(dir, "jobs-*.tmp")
	if err != nil {
		return fmt.Errorf("jobstore: create temp: %w", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("jobstore: write temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("jobstore: close temp: %w", err)
	}
	if err := os.Rename(tmpName, f.path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("jobstore: rename: %w", err)
	}
	return nil
}

// Insert stores a new job. Fails if id already exists.
func (f *FileStore) Insert(_ context.Context, job models.Job) error {
	if job.ID == "" {
		return fmt.Errorf("jobstore: empty job id")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.jobs[job.ID]; ok {
		return fmt.Errorf("jobstore: job %s already exists", job.ID)
	}
	now := time.Now().UTC()
	if job.UpdatedAt == nil {
		job.UpdatedAt = &now
	}
	f.jobs[job.ID] = cloneJob(job)
	if err := f.persistLocked(); err != nil {
		delete(f.jobs, job.ID)
		return err
	}
	return nil
}

// Get returns a job by id.
func (f *FileStore) Get(_ context.Context, id string) (models.Job, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	j, ok := f.jobs[id]
	if !ok {
		return models.Job{}, ErrNotFound
	}
	return cloneJob(j), nil
}

// ListByState returns all jobs in state.
func (f *FileStore) ListByState(_ context.Context, state models.LifecycleState) ([]models.Job, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	var out []models.Job
	for _, j := range f.jobs {
		if j.State == state {
			out = append(out, cloneJob(j))
		}
	}
	return out, nil
}

// ListByDevice returns jobs for deviceID, newest-updated first, optionally
// filtered by state, capped at limit.
func (f *FileStore) ListByDevice(_ context.Context, deviceID string, state models.LifecycleState, limit int) ([]models.Job, error) {
	if limit <= 0 {
		limit = 50
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	var out []models.Job
	for _, j := range f.jobs {
		if j.DeviceID != deviceID {
			continue
		}
		if state != "" && j.State != state {
			continue
		}
		out = append(out, cloneJob(j))
	}
	sort.Slice(out, func(i, k int) bool {
		ti, tk := time.Time{}, time.Time{}
		if out[i].UpdatedAt != nil {
			ti = *out[i].UpdatedAt
		}
		if out[k].UpdatedAt != nil {
			tk = *out[k].UpdatedAt
		}
		return ti.After(tk)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// UpdateProgress updates phase/percent/seq/error without changing lifecycle state.
func (f *FileStore) UpdateProgress(_ context.Context, jobID string, phase string, percent *int, seq int, errSoft string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	j, ok := f.jobs[jobID]
	if !ok {
		return ErrNotFound
	}
	prev := cloneJob(j)
	if phase != "" {
		j.Phase = phase
	}
	if percent != nil {
		p := *percent
		j.Percent = &p
	}
	if seq > j.LastMarkerSeq {
		j.LastMarkerSeq = seq
	}
	if errSoft != "" {
		j.Error = errSoft
	}
	now := time.Now().UTC()
	j.UpdatedAt = &now
	f.jobs[jobID] = j
	if err := f.persistLocked(); err != nil {
		f.jobs[jobID] = prev
		return err
	}
	return nil
}

// UpdateRuntime persists system_id, sol_session_id, and credential_ref.
func (f *FileStore) UpdateRuntime(_ context.Context, jobID string, systemID, solSessionID, credentialRef string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	j, ok := f.jobs[jobID]
	if !ok {
		return ErrNotFound
	}
	prev := cloneJob(j)
	if systemID != "" {
		j.SystemID = systemID
	}
	if solSessionID != "" {
		j.SOLSessionID = solSessionID
	}
	if credentialRef != "" {
		j.CredentialRef = credentialRef
	}
	now := time.Now().UTC()
	j.UpdatedAt = &now
	f.jobs[jobID] = j
	if err := f.persistLocked(); err != nil {
		f.jobs[jobID] = prev
		return err
	}
	return nil
}

// UpdateStages persists stage runner metadata.
func (f *FileStore) UpdateStages(_ context.Context, jobID string, currentStage, installStrategy string, stages []models.JobStage) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	j, ok := f.jobs[jobID]
	if !ok {
		return ErrNotFound
	}
	prev := cloneJob(j)
	j.CurrentStage = currentStage
	j.InstallStrategy = installStrategy
	j.Stages = cloneStages(stages)
	now := time.Now().UTC()
	j.UpdatedAt = &now
	f.jobs[jobID] = j
	if err := f.persistLocked(); err != nil {
		f.jobs[jobID] = prev
		return err
	}
	return nil
}

// Transition sets lifecycle state and optional error message.
func (f *FileStore) Transition(_ context.Context, jobID string, to models.LifecycleState, errMsg string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	j, ok := f.jobs[jobID]
	if !ok {
		return ErrNotFound
	}
	prev := cloneJob(j)
	j.State = to
	if errMsg != "" {
		j.Error = errMsg
	}
	now := time.Now().UTC()
	j.UpdatedAt = &now
	f.jobs[jobID] = j
	if err := f.persistLocked(); err != nil {
		f.jobs[jobID] = prev
		return err
	}
	return nil
}

var _ Store = (*FileStore)(nil)
