// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/sqlite"
	"github.com/mattcburns/shoal/internal/observe/sol"
	"github.com/mattcburns/shoal/internal/primitives"
)

type cliSOLStub struct {
	mu       sync.Mutex
	item     string
	ch       chan string
	observer func([]byte)
}

func (s *cliSOLStub) SetRawObserver(fn func([]byte)) {
	s.mu.Lock()
	s.observer = fn
	s.mu.Unlock()
}

func (s *cliSOLStub) SetByteFilter(func([]byte) []byte) {}

func (s *cliSOLStub) emit(raw string) {
	s.mu.Lock()
	obs := s.observer
	ch := s.ch
	s.mu.Unlock()
	if obs != nil {
		obs([]byte(raw))
	}
	if ch != nil {
		select {
		case ch <- raw:
		default:
		}
	}
}

func (s *cliSOLStub) Open(context.Context, string) (<-chan string, error) {
	s.mu.Lock()
	s.ch = make(chan string, 16)
	ch := s.ch
	s.item = "System BIOS"
	s.mu.Unlock()
	s.emit("\x1b[2J\x1b[1;1HOVMF Setup\x1b[4;4H\x1b[7mSystem BIOS\x1b[0m\r\n")
	return ch, nil
}

func (s *cliSOLStub) Write(p []byte) (int, error) {
	s.mu.Lock()
	if string(p) == "\x1b[B" {
		s.item = "Boot Maintenance"
	}
	item := s.item
	s.mu.Unlock()
	s.emit(fmt.Sprintf("\x1b[2J\x1b[1;1HOVMF Setup\x1b[4;4H\x1b[7m%s\x1b[0m\r\n", item))
	return len(p), nil
}

func (s *cliSOLStub) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ch != nil {
		close(s.ch)
		s.ch = nil
	}
	return nil
}

func TestMenuControlCLICommands(t *testing.T) {
	ctx := t.Context()
	db, err := sqlite.Open(ctx, sqlite.Options{Path: ":memory:", Memory: true, Kind: sqlite.KindShoal})
	if err != nil {
		t.Fatal(err)
	}
	dirStore, _ := directory.NewSQLiteStore(db)
	blobs, _ := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	bmcTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/redfish/v1/", "/redfish/v1":
			_ = json.NewEncoder(w).Encode(map[string]any{"Id": "Root", "Systems": map[string]any{"@odata.id": "/redfish/v1/Systems"}})
		case "/redfish/v1/Systems":
			_ = json.NewEncoder(w).Encode(map[string]any{"Members": []map[string]any{{"@odata.id": "/redfish/v1/Systems/1"}}})
		case "/redfish/v1/Systems/1":
			_ = json.NewEncoder(w).Encode(map[string]any{"@odata.id": "/redfish/v1/Systems/1", "Id": "1", "PowerState": "On", "Boot": map[string]any{"BootSourceOverrideTarget@Redfish.AllowableValues": []string{"BiosSetup"}}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(bmcTS.Close)

	devID, _ := dirStore.UpsertDevice(ctx, models.DeviceIdentity{ID: "cli-menu-1", Name: "cli-menu-1", Serial: "SN-CLI-MENU", BMCIP: bmcTS.URL})
	solStub := &cliSOLStub{}
	kern, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:         t.TempDir(),
		Directory:       dirStore,
		Events:          eventlog.NewMemoryStore(128),
		Blobs:           blobs,
		NewBMC:          func(cfg redfish.Config) (redfish.BMC, error) { cfg.BaseURL = bmcTS.URL; return redfish.NewBMC(cfg) },
		NewSOLTransport: func(models.WatchSession) sol.Transport { return solStub },
	})
	if err != nil {
		t.Fatal(err)
	}
	st, err := kern.StartJob(ctx, primitives.StartJobInput{DeviceID: devID, Intent: "cli menu", AllowDisruptive: true})
	if err != nil {
		t.Fatal(err)
	}
	jobID := st.Job.ID
	srv := api.New(config.Config{}, nil).WithDirectory(dirStore).WithPrimitives(kern)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		_, _ = kern.CancelJob(context.Background(), jobID, "done")
		ts.Close()
		_ = db.Close()
	})

	if code := cmdRedfish([]string{"capabilities", "-api", ts.URL, "-job", jobID, "-bios-attributes", "SriovGlobalEnable"}); code != 0 {
		t.Fatalf("redfish capabilities exited %d", code)
	}
	if code := cmdConsole([]string{"screen", "-api", ts.URL, "-job", jobID, "-cols", "80", "-rows", "25"}); code != 0 {
		t.Fatalf("console screen exited %d", code)
	}
	scr, err := kern.ConsoleScreen(ctx, jobID, 80, 25, "")
	if err != nil {
		t.Fatal(err)
	}
	if code := cmdConsole([]string{"send", "-api", ts.URL, "-job", jobID, "-keys", "DOWN", "-delay-ms", "0", "-expect-screen-hash", "bad"}); code != 4 {
		t.Fatalf("expected exit 4 on screen_changed, got %d", code)
	}
	if code := cmdConsole([]string{"send", "-api", ts.URL, "-job", jobID, "-keys", "DOWN", "-delay-ms", "0", "-expect-screen-hash", scr.ScreenHash, "-wait-settle-ms", "150"}); code != 0 {
		t.Fatalf("console send matching hash exited %d", code)
	}
	outPath := filepath.Join(t.TempDir(), "trace.json")
	if code := cmdConsole([]string{"trace", "-api", ts.URL, "-job", jobID, "-format", "json", "-include-screens", "-out", outPath}); code != 0 {
		t.Fatalf("console trace json -out exited %d", code)
	}
	raw, err := os.ReadFile(outPath)
	if err != nil || !strings.Contains(string(raw), "serial_tui") {
		t.Fatalf("unexpected trace file content: err=%v raw=%s", err, raw)
	}
	if code := cmdConsole([]string{"trace", "-api", ts.URL, "-job", jobID, "-format", "markdown"}); code != 0 {
		t.Fatalf("console trace markdown exited %d", code)
	}
}
