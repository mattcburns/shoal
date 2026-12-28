// SPDX-License-Identifier: AGPL-3.0-or-later

package audit

import (
	"context"
	"time"
)

const (
	DecisionAllow = "allow"
	DecisionDeny  = "deny"
)

type Record struct {
	TS            time.Time `json:"ts"`
	AuditID       string    `json:"audit_id"`
	PrincipalID   string    `json:"principal_id"`
	PrincipalType string    `json:"principal_type"`
	Roles         []string  `json:"roles,omitempty"`
	SourceIP      string    `json:"source_ip,omitempty"`
	Surface       string    `json:"surface"`
	Action        string    `json:"action"`
	Resource      string    `json:"resource"`
	DeviceID      string    `json:"device_id,omitempty"`
	JobID         string    `json:"job_id,omitempty"`
	Decision      string    `json:"decision"`
	StatusCode    int       `json:"status_code,omitempty"`
	Reason        string    `json:"reason,omitempty"`
	TraceID       string    `json:"trace_id,omitempty"`
	Warnings      []string  `json:"warnings,omitempty"`
}

type QueryFilter struct {
	Principal string
	DeviceID  string
	JobID     string
	Action    string
	Decision  string
	Since     time.Time
	Until     time.Time
	Limit     int
	Cursor    string
}

type QueryPage struct {
	Records    []Record
	NextCursor string
}

type Store interface {
	Append(ctx context.Context, rec Record) (Record, error)
	Query(ctx context.Context, f QueryFilter) ([]Record, error)
	QueryPage(ctx context.Context, f QueryFilter) (QueryPage, error)
	PruneOlderThan(ctx context.Context, cutoff time.Time) (int, error)
	Close() error
}

type Forwarder interface {
	Enqueue(rec Record)
	Close()
}
