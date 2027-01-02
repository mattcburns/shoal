// SPDX-License-Identifier: AGPL-3.0-or-later

package sol

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
)

type menuScreenKind string

const (
	menuScreenPOST        menuScreenKind = "post"
	menuScreenBIOSMain    menuScreenKind = "bios_main"
	menuScreenBIOSSub     menuScreenKind = "bios_sub"
	menuScreenBIOSPass    menuScreenKind = "bios_password"
	menuScreenRAIDMain    menuScreenKind = "raid_main"
	menuScreenRAIDConfirm menuScreenKind = "raid_confirm"
)

type fakeMenuFixture struct {
	mu            sync.Mutex
	inR           *io.PipeReader
	inW           *io.PipeWriter
	outR          *io.PipeReader
	outW          *io.PipeWriter
	graphicalOnly bool
	screen        menuScreenKind
	selected      int
	vdExists      bool
	passBuf       []byte
	cancel        context.CancelFunc
	done          chan struct{}
}

func newFakeMenuFixture(graphicalOnly bool) *fakeMenuFixture {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	return &fakeMenuFixture{
		inR:           inR,
		inW:           inW,
		outR:          outR,
		outW:          outW,
		graphicalOnly: graphicalOnly,
		screen:        menuScreenPOST,
		vdExists:      true,
		done:          make(chan struct{}),
	}
}

func (f *fakeMenuFixture) Start() *ReaderTransport {
	ctx, cancel := context.WithCancel(context.Background())
	f.cancel = cancel
	go f.run(ctx)
	return NewDuplexTransport(f.outR, f.inW)
}

func (f *fakeMenuFixture) Close() {
	if f.cancel != nil {
		f.cancel()
	}
	_ = f.inW.Close()
	_ = f.inR.Close()
	<-f.done
	_ = f.outW.Close()
	_ = f.outR.Close()
}

func (f *fakeMenuFixture) emit(s string) {
	if f.graphicalOnly {
		return
	}
	_, _ = io.WriteString(f.outW, s)
}

func (f *fakeMenuFixture) render() {
	f.mu.Lock()
	scr := f.screen
	sel := f.selected
	vd := f.vdExists
	passLen := len(f.passBuf)
	passStr := string(f.passBuf)
	f.mu.Unlock()

	var b strings.Builder
	b.WriteString("\x1b[2J\x1b[1;1H")
	switch scr {
	case menuScreenPOST:
		b.WriteString("\x1b[1;1H┌──────────────────────────────────────────────────────────────────────────────┐")
		b.WriteString("\x1b[2;1H│ Shoal Test Firmware POST                                                     │")
		b.WriteString("\x1b[3;1H└──────────────────────────────────────────────────────────────────────────────┘")
		b.WriteString("\x1b[6;4HPress <F2> for BIOS Setup, <Ctrl><R> for MegaRAID Configuration Utility")
	case menuScreenBIOSMain:
		items := []string{"System Information", "Boot Settings", "Set Admin Password", "Save & Exit"}
		b.WriteString("\x1b[1;1H┌─────────────────────────── BIOS Setup Utility ───────────────────────────────┐")
		for i, item := range items {
			row := 4 + i
			if i == sel {
				fmt.Fprintf(&b, "\x1b[%d;4H\x1b[7m%-30s\x1b[0m", row, item)
			} else {
				fmt.Fprintf(&b, "\x1b[%d;4H%-30s", row, item)
			}
		}
		b.WriteString("\x1b[22;1H└──────────────────────────────────────────────────────────────────────────────┘")
	case menuScreenBIOSSub:
		b.WriteString("\x1b[1;1H┌─────────────────────────── Submenu ──────────────────────────────────────────┐")
		b.WriteString("\x1b[4;4H\x1b[7mBack\x1b[0m")
		b.WriteString("\x1b[22;1H└──────────────────────────────────────────────────────────────────────────────┘")
	case menuScreenBIOSPass:
		b.WriteString("\x1b[1;1H┌─────────────────────────── Admin Password ───────────────────────────────────┐")
		fmt.Fprintf(&b, "\x1b[5;4HEnter Admin Password: %s", passStr)
		if passLen > 0 {
			b.WriteString("\x1b[7;4H\x1b[7m[Press Enter to Save]\x1b[0m")
		}
		b.WriteString("\x1b[22;1H└──────────────────────────────────────────────────────────────────────────────┘")
	case menuScreenRAIDMain:
		items := []string{"VD0: RAID-1 120GB", "Create Virtual Disk", "Delete Virtual Disk", "Exit"}
		if !vd {
			items[0] = "No Virtual Disks"
		}
		b.WriteString("\x1b[1;1H┌───────────────────── MegaRAID Configuration Utility ─────────────────────────┐")
		for i, item := range items {
			row := 4 + i
			if i == sel {
				fmt.Fprintf(&b, "\x1b[%d;4H\x1b[7m%-30s\x1b[0m", row, item)
			} else {
				fmt.Fprintf(&b, "\x1b[%d;4H%-30s", row, item)
			}
		}
		b.WriteString("\x1b[22;1H└──────────────────────────────────────────────────────────────────────────────┘")
	case menuScreenRAIDConfirm:
		b.WriteString("\x1b[1;1H┌─────────────────────────── Confirm Delete ───────────────────────────────────┐")
		b.WriteString("\x1b[5;4HConfirm Delete VD0? [Y/N]")
		b.WriteString("\x1b[7;4H\x1b[7mYES - Delete VD0\x1b[0m")
		b.WriteString("\x1b[22;1H└──────────────────────────────────────────────────────────────────────────────┘")
	}
	f.emit(b.String())
}

func (f *fakeMenuFixture) run(ctx context.Context) {
	defer close(f.done)
	f.render()

	buf := make([]byte, 256)
	var pending []byte
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		n, err := f.inR.Read(buf)
		if n > 0 {
			pending = append(pending, buf[:n]...)
			for len(pending) > 0 {
				consumed := f.handleInput(pending)
				if consumed == 0 {
					break
				}
				pending = append(pending[:0], pending[consumed:]...)
			}
		}
		if err != nil {
			return
		}
	}
}

func (f *fakeMenuFixture) handleInput(p []byte) int {
	if bytes.HasPrefix(p, []byte("\x1bOQ")) || bytes.HasPrefix(p, []byte("\x1b2")) {
		f.mu.Lock()
		if f.screen == menuScreenPOST {
			f.screen = menuScreenBIOSMain
			f.selected = 0
		}
		f.mu.Unlock()
		f.render()
		if bytes.HasPrefix(p, []byte("\x1bOQ")) {
			return 3
		}
		return 2
	}
	if bytes.HasPrefix(p, []byte("\x1b[A")) {
		f.move(-1)
		return 3
	}
	if bytes.HasPrefix(p, []byte("\x1b[B")) {
		f.move(1)
		return 3
	}
	if p[0] == '\x1b' && len(p) == 1 {
		f.mu.Lock()
		switch f.screen {
		case menuScreenBIOSSub, menuScreenBIOSPass:
			f.screen = menuScreenBIOSMain
			f.passBuf = nil
		case menuScreenRAIDConfirm:
			f.screen = menuScreenRAIDMain
		case menuScreenBIOSMain, menuScreenRAIDMain:
			f.screen = menuScreenPOST
		case menuScreenPOST:
		}
		f.mu.Unlock()
		f.render()
		return 1
	}
	if p[0] == '\x12' {
		f.mu.Lock()
		if f.screen == menuScreenPOST {
			f.screen = menuScreenRAIDMain
			f.selected = 0
		}
		f.mu.Unlock()
		f.render()
		return 1
	}
	if p[0] == '\r' || p[0] == '\n' {
		f.enter()
		return 1
	}
	if p[0] == 'Y' || p[0] == 'y' {
		f.mu.Lock()
		if f.screen == menuScreenRAIDConfirm {
			f.vdExists = false
			f.screen = menuScreenRAIDMain
			f.selected = 0
			f.mu.Unlock()
			f.render()
			return 1
		}
		if f.screen == menuScreenBIOSPass {
			f.passBuf = append(f.passBuf, p[0])
			f.mu.Unlock()
			f.emit(string(p[:1]))
			return 1
		}
		f.mu.Unlock()
		return 1
	}
	if p[0] == 'N' || p[0] == 'n' {
		f.mu.Lock()
		if f.screen == menuScreenRAIDConfirm {
			f.screen = menuScreenRAIDMain
			f.mu.Unlock()
			f.render()
			return 1
		}
		if f.screen == menuScreenBIOSPass {
			f.passBuf = append(f.passBuf, p[0])
			f.mu.Unlock()
			f.emit(string(p[:1]))
			return 1
		}
		f.mu.Unlock()
		return 1
	}
	f.mu.Lock()
	if f.screen == menuScreenBIOSPass && p[0] >= 32 && p[0] < 127 {
		f.passBuf = append(f.passBuf, p[0])
		f.mu.Unlock()
		f.emit(string(p[:1]))
		return 1
	}
	f.mu.Unlock()
	return 1
}

func (f *fakeMenuFixture) move(delta int) {
	f.mu.Lock()
	if f.screen == menuScreenBIOSMain || f.screen == menuScreenRAIDMain {
		f.selected = (f.selected + delta + 4) % 4
	}
	f.mu.Unlock()
	f.render()
}

func (f *fakeMenuFixture) enter() {
	f.mu.Lock()
	switch f.screen {
	case menuScreenBIOSMain:
		switch f.selected {
		case 0, 1:
			f.screen = menuScreenBIOSSub
		case 2:
			f.screen = menuScreenBIOSPass
			f.passBuf = nil
		case 3:
			f.screen = menuScreenPOST
		}
	case menuScreenBIOSPass:
		f.screen = menuScreenBIOSMain
		f.selected = 0
		f.passBuf = nil
	case menuScreenBIOSSub:
		f.screen = menuScreenBIOSMain
	case menuScreenRAIDMain:
		switch f.selected {
		case 2:
			if f.vdExists {
				f.screen = menuScreenRAIDConfirm
			}
		case 3:
			f.screen = menuScreenPOST
		}
	case menuScreenRAIDConfirm:
		f.vdExists = false
		f.screen = menuScreenRAIDMain
		f.selected = 0
	case menuScreenPOST:
	}
	f.mu.Unlock()
	f.render()
}
