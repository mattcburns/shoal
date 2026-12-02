// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/mattcburns/shoal/internal/primitives"
)

func (s *Server) registerBootRoutes() {
	s.mux.HandleFunc("GET /v1/boot/ipxe", s.handleBootIPXE)
	s.mux.HandleFunc("GET /v1/boot/kernel", s.handleBootKernel)
	s.mux.HandleFunc("GET /v1/boot/initrd", s.handleBootInitrd)
	s.mux.HandleFunc("GET /v1/boot/squashfs", s.handleBootSquashfs)
}

// handleBootIPXE serves a dynamic iPXE script for hosts matching an active
// job's pending BYO-iPXE boot (by MAC or SMBIOS UUID), or `#!ipxe\nexit\n`
// so unmatched hosts fall through cleanly to local disk boot.
func (s *Server) handleBootIPXE(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")

	if s.primitives == nil {
		_, _ = w.Write([]byte("#!ipxe\nexit\n"))
		return
	}
	baseURL := strings.TrimRight(strings.TrimSpace(s.primitives.GuestBaseURL()), "/")
	if baseURL == "" {
		_, _ = w.Write([]byte("#!ipxe\nexit\n"))
		return
	}

	mac := r.URL.Query().Get("mac")
	uuid := r.URL.Query().Get("uuid")
	match, ok := s.primitives.GuestBroker().MatchPXEBoot(mac, uuid)
	if !ok {
		_, _ = w.Write([]byte("#!ipxe\nexit\n"))
		return
	}

	args := buildIPXEKernelArgs(baseURL, s.primitives.GuestCASHA256(), match)
	var b strings.Builder
	b.WriteString("#!ipxe\n")
	fmt.Fprintf(&b, "kernel %s/v1/boot/kernel %s\n", baseURL, strings.Join(args, " "))
	fmt.Fprintf(&b, "initrd %s/v1/boot/initrd\n", baseURL)
	b.WriteString("boot\n")
	_, _ = w.Write([]byte(b.String()))
}

func buildIPXEKernelArgs(baseURL, caSHA256 string, match primitives.PXEBootMatch) []string {
	args := []string{
		"console=tty0",
		"console=ttyS0,115200n8",
		"shoal.url=" + baseURL,
		"shoal.token=" + match.BootstrapToken,
		"shoal.rootfs=" + baseURL + "/v1/boot/squashfs",
	}
	if pin := strings.TrimSpace(caSHA256); pin != "" {
		args = append(args, "shoal.ca_sha256="+pin)
	}
	if match.ReadOnlyDisks {
		args = append(args, "shoal.ro=1")
	}

	if match.Net != nil && strings.EqualFold(strings.TrimSpace(match.Net.Mode), "static") {
		ipArg := strings.TrimSpace(match.Net.Address)
		if gw := strings.TrimSpace(match.Net.Gateway); gw != "" || len(match.Net.DNS) > 0 {
			ipArg += "::" + gw
			if len(match.Net.DNS) > 0 {
				ipArg += ":" + strings.Join(match.Net.DNS, ",")
			}
		}
		args = append(args, "shoal.ip="+ipArg)
	} else {
		args = append(args, "shoal.net=dhcp")
	}

	if match.Net != nil {
		if match.Net.VLAN > 0 {
			args = append(args, "shoal.vlan="+strconv.Itoa(match.Net.VLAN))
		}
		if m := strings.TrimSpace(match.Net.MAC); m != "" {
			args = append(args, "shoal.mac="+m)
		}
		if iface := strings.TrimSpace(match.Net.Interface); iface != "" {
			args = append(args, "shoal.iface="+iface)
		}
	}
	return args
}

func (s *Server) handleBootKernel(w http.ResponseWriter, r *http.Request) {
	s.serveLiveImageAsset(w, r, "vmlinuz")
}

func (s *Server) handleBootInitrd(w http.ResponseWriter, r *http.Request) {
	s.serveLiveImageAsset(w, r, "initrd.gz")
}

func (s *Server) handleBootSquashfs(w http.ResponseWriter, r *http.Request) {
	s.serveLiveImageAsset(w, r, "filesystem.squashfs", filepath.Join("live", "filesystem.squashfs"))
}

func (s *Server) serveLiveImageAsset(w http.ResponseWriter, r *http.Request, candidates ...string) {
	if s.primitives == nil {
		http.NotFound(w, r)
		return
	}
	liveDir := strings.TrimSpace(s.primitives.LiveImageDir())
	if liveDir == "" {
		http.NotFound(w, r)
		return
	}
	if resolved, err := filepath.EvalSymlinks(liveDir); err == nil && resolved != "" {
		liveDir = resolved
	}
	for _, rel := range candidates {
		target := filepath.Join(liveDir, rel)
		if st, err := os.Stat(target); err == nil && !st.IsDir() {
			w.Header().Set("Content-Type", "application/octet-stream")
			http.ServeFile(w, r, target)
			return
		}
	}
	http.NotFound(w, r)
}
