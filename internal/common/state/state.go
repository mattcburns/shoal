// SPDX-License-Identifier: AGPL-3.0-or-later

// Package state is Shoal's single-file operational store.
// Devices, jobs, causal events, telemetry, encrypted secrets, and export
// cursors live in one go.etcd.io/bbolt database. Blobs, scripts, guidance,
// and bundles stay on the filesystem.
package state

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

// ErrLocked is returned when another process already holds state.db.
// shoal serve owns the file. One-shot commands must use the HTTP API.
var ErrLocked = errors.New("state.db is locked by shoal serve; use the HTTP API")

const schemaVersion = 1

// Bucket names. Values are JSON records unless noted.
const (
	BucketMeta              = "meta"
	BucketDevices           = "devices"
	BucketDevicesBySerial   = "devices_by_serial"
	BucketDevicesByName     = "devices_by_name"
	BucketJobs              = "jobs"
	BucketEvents            = "events"
	BucketEventsByJob       = "events_by_job"
	BucketEventsByDevice    = "events_by_device"
	BucketTelemetryEvents   = "telemetry_events"
	BucketTelemetrySensors  = "telemetry_sensors"
	BucketTelemetryPower    = "telemetry_power"
	BucketTelemetryFirmware = "telemetry_firmware"
	BucketSecrets           = "secrets_local"
	BucketCursors           = "export_cursors"
)

const (
	metaSchema    = "schema_version"
	metaNextEvent = "next_event_seq"
	metaSiteID    = "site_id"
	metaTenantID  = "tenant_id"
)

// Options configures Open.
type Options struct {
	// Timeout is how long to wait for the file lock. Zero uses 1s.
	Timeout time.Duration
	// SiteID defaults to "local".
	SiteID string
	// TenantID defaults to "default".
	TenantID string
}

// DB is one process-wide bbolt database.
// Only one process may open a given file. shoal serve owns it.
type DB struct {
	bolt     *bolt.DB
	path     string
	siteID   string
	tenantID string
}

// Open creates or opens path and applies forward-only bucket setup.
func Open(path string, opt Options) (*DB, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, fmt.Errorf("state: empty path")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("state: mkdir: %w", err)
	}
	timeout := opt.Timeout
	if timeout <= 0 {
		timeout = time.Second
	}
	siteID := strings.TrimSpace(opt.SiteID)
	if siteID == "" {
		siteID = "local"
	}
	tenantID := strings.TrimSpace(opt.TenantID)
	if tenantID == "" {
		tenantID = "default"
	}
	b, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: timeout})
	if err != nil {
		if errors.Is(err, bolt.ErrTimeout) {
			return nil, fmt.Errorf("%w (%s)", ErrLocked, path)
		}
		return nil, fmt.Errorf("state: open %s: %w", path, err)
	}
	db := &DB{bolt: b, path: path, siteID: siteID, tenantID: tenantID}
	if err := db.migrate(); err != nil {
		_ = b.Close()
		return nil, err
	}
	return db, nil
}

func (db *DB) migrate() error {
	return db.bolt.Update(func(tx *bolt.Tx) error {
		names := []string{
			BucketMeta, BucketDevices, BucketDevicesBySerial, BucketDevicesByName,
			BucketJobs, BucketEvents, BucketEventsByJob, BucketEventsByDevice,
			BucketTelemetryEvents, BucketTelemetrySensors, BucketTelemetryPower,
			BucketTelemetryFirmware, BucketSecrets, BucketCursors,
		}
		for _, name := range names {
			if _, err := tx.CreateBucketIfNotExists([]byte(name)); err != nil {
				return fmt.Errorf("state: bucket %s: %w", name, err)
			}
		}
		meta := tx.Bucket([]byte(BucketMeta))
		cur := int(u64Or(meta.Get([]byte(metaSchema))))
		if cur > schemaVersion {
			return fmt.Errorf("state: schema_version %d is newer than this binary (%d)", cur, schemaVersion)
		}
		if err := meta.Put([]byte(metaSchema), u64Bytes(uint64(schemaVersion))); err != nil {
			return err
		}
		if meta.Get([]byte(metaNextEvent)) == nil {
			if err := meta.Put([]byte(metaNextEvent), u64Bytes(1)); err != nil {
				return err
			}
		}
		if meta.Get([]byte(metaSiteID)) == nil {
			if err := meta.Put([]byte(metaSiteID), []byte(db.siteID)); err != nil {
				return err
			}
		}
		if meta.Get([]byte(metaTenantID)) == nil {
			if err := meta.Put([]byte(metaTenantID), []byte(db.tenantID)); err != nil {
				return err
			}
		}
		return nil
	})
}

// Path returns the database file path.
func (db *DB) Path() string { return db.path }

// SiteID is the facility id stamped on new records.
func (db *DB) SiteID() string { return db.siteID }

// TenantID is the tenant stamped on new records. Single-tenant installs use "default".
func (db *DB) TenantID() string { return db.tenantID }

// Update runs fn inside one write transaction.
func (db *DB) Update(fn func(*bolt.Tx) error) error { return db.bolt.Update(fn) }

// View runs fn inside one read-only transaction.
func (db *DB) View(fn func(*bolt.Tx) error) error { return db.bolt.View(fn) }

// Close releases the file lock. Call it before removing the parent directory.
func (db *DB) Close() error {
	if db == nil || db.bolt == nil {
		return nil
	}
	err := db.bolt.Close()
	db.bolt = nil
	return err
}

// Backup writes a consistent snapshot to path. The server keeps running.
// The copy is taken inside a read-only transaction, fsync'd, then renamed
// into place. Do not copy the live file with the shell while serve is running.
func (db *DB) Backup(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("state: empty backup path")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil && !os.IsExist(err) {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := db.WriteTo(f); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	_ = os.Remove(path)
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// WriteTo streams a consistent snapshot to w. n is tx.Size().
func (db *DB) WriteTo(w io.Writer) (int64, error) {
	var n int64
	err := db.bolt.View(func(tx *bolt.Tx) error {
		var werr error
		n, werr = tx.WriteTo(w)
		return werr
	})
	return n, err
}

// AckCursor records that consumer name has consumed events through seq.
// A cursor never moves backward.
func (db *DB) AckCursor(name string, seq uint64) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("state: empty cursor name")
	}
	return db.bolt.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(BucketCursors))
		cur := u64Or(b.Get([]byte(name)))
		if seq < cur {
			seq = cur
		}
		return b.Put([]byte(name), u64Bytes(seq))
	})
}

// MinCursor reports the lowest registered ack. ok is false when no cursor exists.
// Retention must not delete events past this seq while a consumer is registered.
func (db *DB) MinCursor() (seq uint64, ok bool) {
	_ = db.bolt.View(func(tx *bolt.Tx) error {
		c := tx.Bucket([]byte(BucketCursors)).Cursor()
		for k, v := c.First(); k != nil; k, v = c.Next() {
			n := u64Or(v)
			if !ok || n < seq {
				seq = n
				ok = true
			}
		}
		return nil
	})
	return seq, ok
}

// AllocEventSeq reserves the next causal event sequence number.
func (db *DB) AllocEventSeq(tx *bolt.Tx) (uint64, error) {
	meta := tx.Bucket([]byte(BucketMeta))
	seq := u64Or(meta.Get([]byte(metaNextEvent)))
	if seq == 0 {
		seq = 1
	}
	if err := meta.Put([]byte(metaNextEvent), u64Bytes(seq+1)); err != nil {
		return 0, err
	}
	return seq, nil
}

// U64Key encodes n as an 8-byte big-endian key so cursors walk in seq order.
func U64Key(n uint64) []byte { return u64Bytes(n) }

// ParseU64Key decodes an 8-byte key.
func ParseU64Key(b []byte) uint64 { return u64Or(b) }

func u64Bytes(n uint64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], n)
	return b[:]
}

func u64Or(b []byte) uint64 {
	if len(b) != 8 {
		return 0
	}
	return binary.BigEndian.Uint64(b)
}

// NewUUIDv7 returns a time-ordered UUID version 7 string.
// The layout follows RFC 9562. crypto/rand fills the random bits.
func NewUUIDv7() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		ms := uint64(time.Now().UnixNano())
		binary.BigEndian.PutUint64(b[0:8], ms)
		binary.BigEndian.PutUint64(b[8:16], ms^0x9e3779b97f4a7c15)
	}
	ms := uint64(time.Now().UnixMilli())
	b[0] = byte(ms >> 40)
	b[1] = byte(ms >> 32)
	b[2] = byte(ms >> 24)
	b[3] = byte(ms >> 16)
	b[4] = byte(ms >> 8)
	b[5] = byte(ms)
	b[6] = (b[6] & 0x0f) | 0x70
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
