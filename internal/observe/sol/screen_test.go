// SPDX-License-Identifier: AGPL-3.0-or-later

package sol

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestScreenDimensionsAndClamping(t *testing.T) {
	s := NewScreen(0, 0)
	snap := s.Snapshot()
	if snap.Cols != 80 || snap.Rows != 25 {
		t.Fatalf("expected default 80x25, got %dx%d", snap.Cols, snap.Rows)
	}
	if snap.NonEmpty {
		t.Fatal("expected blank screen to report NonEmpty=false")
	}

	small := NewScreen(10, 4).Snapshot()
	if small.Cols != 40 || small.Rows != 12 {
		t.Fatalf("expected clamped min 40x12, got %dx%d", small.Cols, small.Rows)
	}
	big := NewScreen(300, 120).Snapshot()
	if big.Cols != 160 || big.Rows != 60 {
		t.Fatalf("expected clamped max 160x60, got %dx%d", big.Cols, big.Rows)
	}
}

func TestScreenCSISequencesHighlightsAndHash(t *testing.T) {
	s := NewScreen(80, 25)
	s.Write([]byte("\x1b[2J\x1b[1;1H┌──┐\x1b[2;1H│OK│\x1b[3;1H└──┘"))
	s.Write([]byte("\x1b[5;4H\x1b[7mSystem BIOS\x1b[0m"))
	s.Write([]byte("\x1b[6;4H\x1b[44mBoot Settings\x1b[0m"))
	s.Write([]byte("\x1b[8;10HABCDEF\x1b[2D!\x1b[K"))
	s.Write([]byte("\x1b7\x1b[10;1HSaved\x1b8X"))

	snap1 := s.Snapshot()
	if !snap1.NonEmpty {
		t.Fatal("expected NonEmpty=true")
	}
	if snap1.Generation == 0 {
		t.Fatal("expected Generation > 0")
	}
	if !strings.Contains(snap1.Lines[0], "┌──┐") || !strings.Contains(snap1.Lines[1], "│OK│") {
		t.Fatalf("box drawing lost: %q %q", snap1.Lines[0], snap1.Lines[1])
	}
	if !strings.Contains(snap1.Lines[7], "ABCD!X") {
		t.Fatalf("expected cursor move/EL/save/restore result ABCD!X, got %q", snap1.Lines[7])
	}
	if len(snap1.Highlighted) < 2 {
		t.Fatalf("expected at least 2 highlighted regions (reverse + bg color), got %+v", snap1.Highlighted)
	}
	if !strings.Contains(snap1.Highlighted[0].Text, "System BIOS") {
		t.Fatalf("expected first highlight System BIOS, got %+v", snap1.Highlighted[0])
	}
	if !strings.Contains(snap1.Highlighted[1].Text, "Boot Settings") {
		t.Fatalf("expected second highlight Boot Settings, got %+v", snap1.Highlighted[1])
	}

	s.Write([]byte("\x1b[5;4HSystem BIOS\x1b[6;4H\x1b[7mBoot Settings\x1b[0m"))
	snap2 := s.Snapshot()
	if snap2.ScreenHash == snap1.ScreenHash {
		t.Fatal("expected ScreenHash to change when highlight moves")
	}
	if snap2.Generation <= snap1.Generation {
		t.Fatalf("expected Generation to increase: %d -> %d", snap1.Generation, snap2.Generation)
	}
}

func TestScreenScrollRegionAndClearModes(t *testing.T) {
	s := NewScreen(40, 12)
	s.Write([]byte("\x1b[2;4r\x1b[2;1HL1\x1b[3;1HL2\x1b[4;1HL3\r\nL4"))
	snap := s.Snapshot()
	if !strings.HasPrefix(snap.Lines[1], "L2") || !strings.HasPrefix(snap.Lines[2], "L3") || !strings.HasPrefix(snap.Lines[3], "L4") {
		t.Fatalf("unexpected scroll region lines: %q %q %q", snap.Lines[1], snap.Lines[2], snap.Lines[3])
	}
	s.Write([]byte("\x1b[2;1H\x1b[0J"))
	snap2 := s.Snapshot()
	if strings.TrimSpace(snap2.Lines[1]) != "" || strings.TrimSpace(snap2.Lines[3]) != "" {
		t.Fatalf("expected lines below cursor cleared, got %q / %q", snap2.Lines[1], snap2.Lines[3])
	}
	s.Write([]byte("\x1b[s\x1b[1;1HTOP\x1b[uZ"))
	snap3 := s.Snapshot()
	if !strings.HasPrefix(snap3.Lines[0], "TOP") || !strings.HasPrefix(snap3.Lines[1], "Z") {
		t.Fatalf("unexpected CSI s/u result: %q / %q", snap3.Lines[0], snap3.Lines[1])
	}
}

func TestScreenInteractiveMenuFixtureNavigation(t *testing.T) {
	fx := newFakeMenuFixture(false)
	tr := fx.Start()
	defer fx.Close()

	scr := NewScreen(80, 25)
	tr.SetRawObserver(scr.Write)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ch, err := tr.Open(ctx, "fixture")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = tr.Close() }()
	go func() {
		for range ch {
		}
	}()

	waitFor := func(cond func(ScreenSnapshot) bool, desc string) ScreenSnapshot {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			sn := scr.Snapshot()
			if cond(sn) {
				return sn
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s; screen=%q", desc, scr.Snapshot().Text)
		return ScreenSnapshot{}
	}

	waitFor(func(sn ScreenSnapshot) bool {
		return strings.Contains(sn.Text, "Press <F2> for BIOS Setup")
	}, "POST screen")

	f2, _, err := EncodeKey("F2", "vt100+", nil)
	if err != nil {
		t.Fatalf("EncodeKey F2: %v", err)
	}
	if _, err := tr.Write(f2); err != nil {
		t.Fatalf("Write F2: %v", err)
	}

	sn := waitFor(func(sn ScreenSnapshot) bool {
		return len(sn.Highlighted) > 0 && strings.Contains(sn.Highlighted[0].Text, "System Information")
	}, "BIOS Setup main menu")

	down, _, _ := EncodeKey("DOWN", "vt100+", nil)
	if _, err := tr.Write(down); err != nil {
		t.Fatalf("Write DOWN: %v", err)
	}
	sn2 := waitFor(func(sn ScreenSnapshot) bool {
		return len(sn.Highlighted) > 0 && strings.Contains(sn.Highlighted[0].Text, "Boot Settings")
	}, "Boot Settings highlight")
	if sn2.ScreenHash == sn.ScreenHash {
		t.Fatal("expected ScreenHash change after DOWN")
	}

	esc, _, _ := EncodeKey("ESC", "vt100+", nil)
	_, _ = tr.Write(esc)
	waitFor(func(sn ScreenSnapshot) bool {
		return strings.Contains(sn.Text, "Press <F2> for BIOS Setup")
	}, "return to POST")

	ctrlR, _, _ := EncodeKey("CTRL_R", "vt100", nil)
	_, _ = tr.Write(ctrlR)
	waitFor(func(sn ScreenSnapshot) bool {
		return strings.Contains(sn.Text, "MegaRAID Configuration Utility") && strings.Contains(sn.Text, "VD0: RAID-1")
	}, "MegaRAID menu")
}
