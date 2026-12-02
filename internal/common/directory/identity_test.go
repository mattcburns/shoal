// SPDX-License-Identifier: AGPL-3.0-or-later

package directory

import (
	"context"
	"reflect"
	"testing"

	"github.com/mattcburns/shoal/internal/common/models"
)

func TestDeviceIdentityNormalizationAndPersistence(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	fs, err := NewFileStore(dir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	id, err := fs.UpsertDevice(ctx, models.DeviceIdentity{
		Serial:         "SN-PXE-01",
		BMCIP:          "192.0.2.77",
		LifecycleState: models.StateAvailable,
		SMBIOSUUID:     "  11111111-AAAA-BBBB-CCCC-222222222222 ",
		MACs:           []string{"AA-BB-CC-DD-EE-FF", "aa:bb:cc:dd:ee:ff", " 52:54:00:AB:CD:EF "},
		GuestNet: &models.GuestNetConfig{
			Mode:    "static",
			Address: "10.20.30.40/24",
			Gateway: "10.20.30.1",
			VLAN:    100,
		},
	})
	if err != nil {
		t.Fatalf("UpsertDevice: %v", err)
	}

	// Reload from disk in a fresh FileStore instance.
	fs2, err := NewFileStore(dir)
	if err != nil {
		t.Fatalf("reload NewFileStore: %v", err)
	}
	got, err := fs2.GetDevice(ctx, id)
	if err != nil {
		t.Fatalf("GetDevice: %v", err)
	}
	if got.SMBIOSUUID != "11111111-aaaa-bbbb-cccc-222222222222" {
		t.Fatalf("unexpected SMBIOSUUID: %q", got.SMBIOSUUID)
	}
	wantMACs := []string{"aa:bb:cc:dd:ee:ff", "52:54:00:ab:cd:ef"}
	if !reflect.DeepEqual(got.MACs, wantMACs) {
		t.Fatalf("unexpected MACs: got %v want %v", got.MACs, wantMACs)
	}
	if got.GuestNet == nil || got.GuestNet.Address != "10.20.30.40/24" || got.GuestNet.VLAN != 100 {
		t.Fatalf("unexpected GuestNet: %+v", got.GuestNet)
	}
}
