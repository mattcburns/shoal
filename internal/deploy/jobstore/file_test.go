package jobstore

import (
	"context"
	"errors"
	"testing"

	"github.com/mattcburns/shoal/internal/common/models"
)

func TestFileStoreRoundTrip(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	s, err := NewFileStore(dir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}

	if _, err := s.Get(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}

	job := models.Job{
		ID:          "job-1",
		DeviceID:    "dev-1",
		State:       models.StateProvisioning,
		Phase:       "BOOT",
		BMCEndpoint: "https://bmc.local",
	}
	if err := s.Insert(ctx, job); err != nil {
		t.Fatalf("Insert: %v", err)
	}

	pct := 50
	if err := s.UpdateProgress(ctx, "job-1", "IMAGE_WRITE", &pct, 4, ""); err != nil {
		t.Fatalf("UpdateProgress: %v", err)
	}
	if err := s.UpdateRuntime(ctx, "job-1", "System.Embedded.1", "sol-1", "cred-1"); err != nil {
		t.Fatalf("UpdateRuntime: %v", err)
	}
	if err := s.Transition(ctx, "job-1", models.StateProvisioned, ""); err != nil {
		t.Fatalf("Transition: %v", err)
	}

	// Reopen from disk and verify durability.
	s2, err := NewFileStore(dir)
	if err != nil {
		t.Fatalf("reopen NewFileStore: %v", err)
	}
	got, err := s2.Get(ctx, "job-1")
	if err != nil {
		t.Fatalf("Get after reopen: %v", err)
	}
	if got.State != models.StateProvisioned || got.Phase != "IMAGE_WRITE" || got.Percent == nil || *got.Percent != 50 {
		t.Fatalf("unexpected job after reopen: %+v", got)
	}
	if got.SystemID != "System.Embedded.1" || got.CredentialRef != "cred-1" || got.LastMarkerSeq != 4 {
		t.Fatalf("unexpected runtime fields: %+v", got)
	}

	list, err := s2.ListByDevice(ctx, "dev-1", "", 10)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListByDevice: %v len=%d", err, len(list))
	}
}
