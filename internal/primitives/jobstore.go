// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/mattcburns/shoal/internal/common/sqlite"
)

type JobStore interface {
	ListJobs() ([]AgentJob, error)
	GetJob(id string) (AgentJob, error)
	SaveJob(job AgentJob) error
}

type MemoryJobStore struct {
	mu   sync.Mutex
	jobs map[string]AgentJob
}

func NewMemoryJobStore() *MemoryJobStore {
	return &MemoryJobStore{jobs: make(map[string]AgentJob)}
}

func (s *MemoryJobStore) ListJobs() ([]AgentJob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]AgentJob, 0, len(s.jobs))
	for _, j := range s.jobs {
		out = append(out, cloneJob(&j))
	}
	return out, nil
}

func (s *MemoryJobStore) GetJob(id string) (AgentJob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, ok := s.jobs[id]
	if !ok {
		return AgentJob{}, fmt.Errorf("%w: job %q not found", ErrNotFound, id)
	}
	return cloneJob(&j), nil
}

func (s *MemoryJobStore) SaveJob(job AgentJob) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.jobs[job.ID] = cloneJob(&job)
	return nil
}

type SQLiteJobStore struct {
	db *sqlite.DB
}

func NewSQLiteJobStore(db *sqlite.DB) (*SQLiteJobStore, error) {
	if db == nil || db.Writer() == nil || db.Reader() == nil {
		return nil, fmt.Errorf("primitives: sqlite database is required")
	}
	return &SQLiteJobStore{db: db}, nil
}

func (s *SQLiteJobStore) ListJobs() ([]AgentJob, error) {
	ctx := context.Background()
	rows, err := s.db.Reader().QueryContext(ctx, `SELECT data_json FROM jobs`)
	if err != nil {
		return nil, fmt.Errorf("primitives: list jobs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []AgentJob
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

func (s *SQLiteJobStore) GetJob(id string) (AgentJob, error) {
	row := s.db.Reader().QueryRowContext(context.Background(), `SELECT data_json FROM jobs WHERE id = ?`, id)
	j, err := scanJob(row)
	if errors.Is(err, sql.ErrNoRows) {
		return AgentJob{}, fmt.Errorf("%w: job %q not found", ErrNotFound, id)
	}
	if err != nil {
		return AgentJob{}, fmt.Errorf("primitives: get job %q: %w", id, err)
	}
	return j, nil
}

func (s *SQLiteJobStore) SaveJob(job AgentJob) error {
	raw, err := json.Marshal(job)
	if err != nil {
		return err
	}
	created := job.CreatedAt.UTC()
	if created.IsZero() {
		created = time.Now().UTC()
	}
	var idem any
	if job.IdempotencyKey != "" {
		idem = job.IdempotencyKey
	}
	_, err = s.db.Writer().ExecContext(context.Background(), `
		INSERT INTO jobs (id, device_id, state, created_at, idempotency_key, data_json)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			device_id = excluded.device_id,
			state = excluded.state,
			created_at = excluded.created_at,
			idempotency_key = excluded.idempotency_key,
			data_json = excluded.data_json
	`, job.ID, job.DeviceID, job.State, created.Format(time.RFC3339Nano), idem, string(raw))
	if err != nil {
		return fmt.Errorf("primitives: save job: %w", err)
	}
	return nil
}

func scanJob(sc interface{ Scan(dest ...any) error }) (AgentJob, error) {
	var raw string
	if err := sc.Scan(&raw); err != nil {
		return AgentJob{}, err
	}
	var j AgentJob
	if err := json.Unmarshal([]byte(raw), &j); err != nil {
		return AgentJob{}, err
	}
	return j, nil
}

var (
	_ JobStore = (*MemoryJobStore)(nil)
	_ JobStore = (*SQLiteJobStore)(nil)
)
