// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/mattcburns/shoal/internal/common/sqlite"
)

type JobListQuery struct {
	DeviceID string
	State    string
	Limit    int
	Cursor   string
}

type JobPage struct {
	Jobs       []AgentJob
	NextCursor string
}

type JobStore interface {
	ListJobs() ([]AgentJob, error)
	ListJobsPage(q JobListQuery) (JobPage, error)
	ListHotJobs(terminalLimit int) ([]AgentJob, error)
	GetJob(id string) (AgentJob, error)
	GetJobByIdempotency(deviceID, key string) (AgentJob, bool, error)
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

func (s *MemoryJobStore) ListJobsPage(q JobListQuery) (JobPage, error) {
	all, err := s.ListJobs()
	if err != nil {
		return JobPage{}, err
	}
	return pageJobs(all, q)
}

func (s *MemoryJobStore) ListHotJobs(terminalLimit int) ([]AgentJob, error) {
	all, err := s.ListJobs()
	if err != nil {
		return nil, err
	}
	return hotJobs(all, terminalLimit), nil
}

func (s *MemoryJobStore) GetJobByIdempotency(deviceID, key string) (AgentJob, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key = strings.TrimSpace(key)
	deviceID = strings.TrimSpace(deviceID)
	if key == "" {
		return AgentJob{}, false, nil
	}
	for _, j := range s.jobs {
		if j.IdempotencyKey == key && (deviceID == "" || j.DeviceID == deviceID) {
			return cloneJob(&j), true, nil
		}
	}
	return AgentJob{}, false, nil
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

func (s *SQLiteJobStore) ListJobsPage(q JobListQuery) (JobPage, error) {
	limit := sqlite.ClampPageLimit(q.Limit, sqlite.DefaultPageLimit)
	createdAt, id := "", ""
	if strings.TrimSpace(q.Cursor) != "" {
		cur, err := sqlite.DecodeCursor(q.Cursor)
		if err != nil {
			return JobPage{}, fmt.Errorf("primitives: invalid cursor: %w", err)
		}
		if len(cur.Keys) != 2 {
			return JobPage{}, fmt.Errorf("primitives: %w", sqlite.ErrInvalidCursor)
		}
		createdAt, id = cur.Keys[0], cur.Keys[1]
	}
	query := `SELECT created_at, id, data_json FROM jobs WHERE 1=1`
	args := make([]any, 0, 8)
	if deviceID := strings.TrimSpace(q.DeviceID); deviceID != "" {
		query += ` AND device_id = ?`
		args = append(args, deviceID)
	}
	if state := strings.TrimSpace(q.State); state != "" {
		query += ` AND LOWER(state) = LOWER(?)`
		args = append(args, state)
	}
	if createdAt != "" {
		pred, err := sqlite.KeysetPredicate([]string{"created_at", "id"}, true)
		if err != nil {
			return JobPage{}, err
		}
		query += ` AND ` + pred
		args = append(args, sqlite.KeysetArgs([]string{createdAt, id})...)
	}
	query += ` ORDER BY created_at DESC, id DESC LIMIT ?`
	args = append(args, limit+1)
	rows, err := s.db.Reader().QueryContext(context.Background(), query, args...)
	if err != nil {
		return JobPage{}, fmt.Errorf("primitives: list jobs page: %w", err)
	}
	defer func() { _ = rows.Close() }()
	jobs := make([]AgentJob, 0, limit+1)
	keys := make([][2]string, 0, limit+1)
	for rows.Next() {
		var created, jobID, raw string
		if err := rows.Scan(&created, &jobID, &raw); err != nil {
			return JobPage{}, err
		}
		var j AgentJob
		if err := json.Unmarshal([]byte(raw), &j); err != nil {
			return JobPage{}, err
		}
		jobs = append(jobs, j)
		keys = append(keys, [2]string{created, jobID})
	}
	if err := rows.Err(); err != nil {
		return JobPage{}, err
	}
	page := JobPage{Jobs: jobs}
	if len(jobs) > limit {
		page.Jobs = jobs[:limit]
		next, err := sqlite.NextCursor(true, keys[limit-1][0], keys[limit-1][1])
		if err != nil {
			return JobPage{}, err
		}
		page.NextCursor = next
	}
	if page.Jobs == nil {
		page.Jobs = []AgentJob{}
	}
	return page, nil
}

func (s *SQLiteJobStore) ListHotJobs(terminalLimit int) ([]AgentJob, error) {
	if terminalLimit <= 0 {
		terminalLimit = defaultHotTerminalJobs
	}
	rows, err := s.db.Reader().QueryContext(context.Background(), `
		SELECT data_json FROM jobs
		WHERE state IN (?, ?)
		UNION ALL
		SELECT data_json FROM (
			SELECT data_json FROM jobs
			WHERE state NOT IN (?, ?)
			ORDER BY created_at DESC, id DESC
			LIMIT ?
		)
	`, JobStateActive, JobStateAwaitingApproval, JobStateActive, JobStateAwaitingApproval, terminalLimit)
	if err != nil {
		return nil, fmt.Errorf("primitives: list hot jobs: %w", err)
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

func (s *SQLiteJobStore) GetJobByIdempotency(deviceID, key string) (AgentJob, bool, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return AgentJob{}, false, nil
	}
	deviceID = strings.TrimSpace(deviceID)
	var row *sql.Row
	if deviceID != "" {
		row = s.db.Reader().QueryRowContext(context.Background(), `SELECT data_json FROM jobs WHERE idempotency_key = ? AND device_id = ?`, key, deviceID)
	} else {
		row = s.db.Reader().QueryRowContext(context.Background(), `SELECT data_json FROM jobs WHERE idempotency_key = ? ORDER BY created_at DESC, id DESC LIMIT 1`, key)
	}
	j, err := scanJob(row)
	if errors.Is(err, sql.ErrNoRows) {
		return AgentJob{}, false, nil
	}
	if err != nil {
		return AgentJob{}, false, fmt.Errorf("primitives: idempotency lookup: %w", err)
	}
	return j, true, nil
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
	`, job.ID, job.DeviceID, job.State, sqlite.FormatTimestamp(created), idem, string(raw))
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
