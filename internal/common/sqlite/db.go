// SPDX-License-Identifier: AGPL-3.0-or-later

package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"

	sqliteDriver "modernc.org/sqlite"
)

func init() {
	sql.Register(driverName, &sqliteDriver.Driver{})
}

const (
	driverName         = "shoal-sqlite"
	minReaderConns     = 4
	memoryTelemetryDSN = "file::memory:?cache=shared"
)

var nextMemDBID atomic.Uint64

type Kind int

const (
	KindShoal Kind = iota + 1
	KindTelemetry
)

type Options struct {
	Path   string
	Memory bool
	Kind   Kind
}

type DB struct {
	writer *sql.DB
	reader *sql.DB
	path   string
	memory bool
	kind   Kind
	mu     sync.RWMutex
	closed bool
}

func Open(ctx context.Context, opts Options) (*DB, error) {
	if opts.Kind != KindShoal && opts.Kind != KindTelemetry {
		return nil, fmt.Errorf("sqlite: invalid database kind")
	}
	path := strings.TrimSpace(opts.Path)
	if !opts.Memory && path == "" {
		return nil, fmt.Errorf("sqlite: empty database path")
	}
	if opts.Memory && (path == "" || path == memoryTelemetryDSN) {
		path = fmt.Sprintf("file:shoal_mem_%d?mode=memory&cache=shared", nextMemDBID.Add(1))
	}
	if !opts.Memory {
		abs, err := filepath.Abs(path)
		if err != nil {
			return nil, fmt.Errorf("sqlite: resolve path: %w", err)
		}
		path = abs
		if err := ensureParentDir(path); err != nil {
			return nil, err
		}
		if err := ensureDBFile(path); err != nil {
			return nil, err
		}
	}

	writer, err := sql.Open(driverName, buildWriterDSN(path, opts.Memory))
	if err != nil {
		return nil, fmt.Errorf("sqlite: open writer: %w", err)
	}
	writer.SetMaxOpenConns(1)
	writer.SetMaxIdleConns(1)
	if err := writer.PingContext(ctx); err != nil {
		_ = writer.Close()
		return nil, fmt.Errorf("sqlite: ping writer: %w", err)
	}
	if err := applyWriterPragmas(ctx, writer, opts.Memory); err != nil {
		_ = writer.Close()
		return nil, err
	}
	if err := migrate(ctx, writer, opts.Kind); err != nil {
		_ = writer.Close()
		return nil, err
	}
	if !opts.Memory {
		if err := restrictDBFiles(path); err != nil {
			_ = writer.Close()
			return nil, err
		}
	}

	reader, err := sql.Open(driverName, buildReaderDSN(path, opts.Memory))
	if err != nil {
		_ = writer.Close()
		return nil, fmt.Errorf("sqlite: open reader: %w", err)
	}
	n := readerPoolSize()
	reader.SetMaxOpenConns(n)
	reader.SetMaxIdleConns(n)
	if err := reader.PingContext(ctx); err != nil {
		_ = reader.Close()
		_ = writer.Close()
		return nil, fmt.Errorf("sqlite: ping reader: %w", err)
	}
	if !opts.Memory {
		if err := restrictDBFiles(path); err != nil {
			_ = reader.Close()
			_ = writer.Close()
			return nil, err
		}
	}

	return &DB{
		writer: writer,
		reader: reader,
		path:   path,
		memory: opts.Memory,
		kind:   opts.Kind,
	}, nil
}

func (d *DB) Writer() *sql.DB {
	if d == nil {
		return nil
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.writer
}

func (d *DB) Reader() *sql.DB {
	if d == nil {
		return nil
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.reader
}

func (d *DB) Path() string {
	if d == nil {
		return ""
	}
	return d.path
}

func (d *DB) Kind() Kind {
	if d == nil {
		return 0
	}
	return d.kind
}

func (d *DB) Memory() bool {
	if d == nil {
		return false
	}
	return d.memory
}

func (d *DB) UserVersion(ctx context.Context) (int, error) {
	if d == nil {
		return 0, fmt.Errorf("sqlite: database is closed")
	}
	r := d.Reader()
	if r == nil {
		return 0, fmt.Errorf("sqlite: database is closed")
	}
	var version int
	if err := r.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return 0, fmt.Errorf("sqlite: user_version: %w", err)
	}
	return version, nil
}

func (d *DB) Close() error {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil
	}
	d.closed = true
	var errs []error
	if d.reader != nil {
		if err := d.reader.Close(); err != nil {
			errs = append(errs, err)
		}
		d.reader = nil
	}
	if d.writer != nil {
		if err := d.writer.Close(); err != nil {
			errs = append(errs, err)
		}
		d.writer = nil
	}
	return errors.Join(errs...)
}

func readerPoolSize() int {
	n := runtime.NumCPU()
	if n < minReaderConns {
		return minReaderConns
	}
	return n
}

func buildWriterDSN(path string, memory bool) string {
	q := url.Values{}
	q.Set("_auto_vacuum", "INCREMENTAL")
	q.Set("_busy_timeout", "5000")
	q.Set("_foreign_keys", "ON")
	q.Set("_synchronous", "NORMAL")
	uri := fileURI(path, memory)
	if memory {
		q.Set("cache", "shared")
		if uri != "file::memory:" {
			q.Set("mode", "memory")
		}
	} else {
		q.Set("_journal_mode", "WAL")
		q.Set("_txlock", "immediate")
	}
	return uri + "?" + q.Encode()
}

func buildReaderDSN(path string, memory bool) string {
	q := url.Values{}
	q.Set("_busy_timeout", "5000")
	q.Set("_foreign_keys", "ON")
	q.Set("_query_only", "ON")
	uri := fileURI(path, memory)
	if memory {
		q.Set("cache", "shared")
		q.Set("mode", "memory")
		return uri + "?" + q.Encode()
	}
	q.Set("mode", "ro")
	return uri + "?" + q.Encode()
}

func fileURI(path string, memory bool) string {
	if memory {
		if strings.HasPrefix(path, "file:") {
			base, _, _ := strings.Cut(path, "?")
			return base
		}
		return "file:" + path
	}
	slash := filepath.ToSlash(path)
	if !strings.HasPrefix(slash, "/") {
		slash = "/" + slash
	}
	u := url.URL{Scheme: "file", Path: slash}
	return u.String()
}

func applyWriterPragmas(ctx context.Context, db *sql.DB, memory bool) error {
	checks := []struct {
		query string
		want  string
	}{
		{"PRAGMA foreign_keys", "1"},
		{"PRAGMA busy_timeout", "5000"},
		{"PRAGMA synchronous", "1"},
		{"PRAGMA auto_vacuum", "2"},
	}
	if !memory {
		checks = append(checks, struct {
			query string
			want  string
		}{"PRAGMA journal_mode", "wal"})
	}
	for _, c := range checks {
		var got string
		if err := db.QueryRowContext(ctx, c.query).Scan(&got); err != nil {
			return fmt.Errorf("sqlite: %s: %w", c.query, err)
		}
		if !strings.EqualFold(got, c.want) {
			return fmt.Errorf("sqlite: %s = %q, want %q", c.query, got, c.want)
		}
	}
	return nil
}
