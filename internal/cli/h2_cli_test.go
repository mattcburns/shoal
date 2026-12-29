// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/common/secrets"
)

func TestWaitForShutdownCallsStopBeforeDrain(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var order []string
	code := waitForShutdown(ctx, func() {
		order = append(order, "stop")
	}, make(chan error), func() {
		order = append(order, "drain")
	}, func(error) int {
		t.Fatal("unexpected error callback")
		return 1
	})
	if code != 0 {
		t.Fatalf("expected exit 0, got %d", code)
	}
	if strings.Join(order, ",") != "stop,drain" {
		t.Fatalf("expected stop before drain, got %v", order)
	}

	errCh := make(chan error, 1)
	errCh <- http.ErrServerClosed
	code = waitForShutdown(t.Context(), func() {
		t.Fatal("stop should not be called on errCh")
	}, errCh, func() {
		t.Fatal("drain should not be called on errCh")
	}, func(err error) int {
		if !errors.Is(err, http.ErrServerClosed) {
			t.Fatalf("unexpected err: %v", err)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("expected exit 0 for ErrServerClosed, got %d", code)
	}

	boom := errors.New("listen boom")
	errCh <- boom
	code = waitForShutdown(t.Context(), func() {}, errCh, func() {}, func(err error) int {
		if !errors.Is(err, boom) {
			t.Fatalf("unexpected err: %v", err)
		}
		return 1
	})
	if code != 1 {
		t.Fatalf("expected exit 1 for server error, got %d", code)
	}
}

func TestCmdSecretsRekeyJSON(t *testing.T) {
	dir := t.TempDir()
	oldKey := strings.Repeat("aa", 32)
	newKey := strings.Repeat("bb", 32)
	ef, err := secrets.NewEncryptedFile(secrets.EncryptedFileOptions{Dir: dir, Key: oldKey})
	if err != nil {
		t.Fatal(err)
	}
	if err := ef.Put(t.Context(), "bmc-1", secrets.Credential{Username: "admin", Password: "pw1"}); err != nil {
		t.Fatal(err)
	}

	origStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	code := cmdSecretsRekey([]string{"-dir", dir, "-old-key", oldKey, "-new-key", newKey, "-json"})
	_ = w.Close()
	os.Stdout = origStdout
	raw, _ := io.ReadAll(r)
	_ = r.Close()

	if code != 0 {
		t.Fatalf("cmdSecretsRekey -json exit=%d out=%s", code, string(raw))
	}
	var out struct {
		Rekeyed          int    `json:"rekeyed"`
		Dir              string `json:"dir"`
		MasterKeyUpdated bool   `json:"master_key_updated"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("invalid json output %q: %v", string(raw), err)
	}
	if out.Rekeyed != 1 || out.Dir != dir || out.MasterKeyUpdated {
		t.Fatalf("unexpected json output: %+v", out)
	}
	ef2, err := secrets.NewEncryptedFile(secrets.EncryptedFileOptions{Dir: dir, Key: newKey})
	if err != nil {
		t.Fatal(err)
	}
	got, err := ef2.Get(t.Context(), "bmc-1")
	if err != nil || got.Password != "pw1" {
		t.Fatalf("expected secret decrypted with new key, got err=%v cred=%+v", err, got)
	}
}
