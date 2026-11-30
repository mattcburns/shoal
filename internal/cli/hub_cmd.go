// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"context"
	"flag"
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/hub"
)

func cmdHub(args []string) int {
	fs := flag.NewFlagSet("hub", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	addr := fs.String("addr", envOr("SHOAL_HUB_ADDR", ":8443"), "HTTPS listen address")
	dsn := fs.String("db", os.Getenv("SHOAL_HUB_DATABASE_URL"), "Postgres DSN (required)")
	token := fs.String("token", os.Getenv("SHOAL_HUB_API_TOKEN"), "bearer token for /v1 and /mcp")
	bootstrap := fs.String("bootstrap-token", os.Getenv("SHOAL_HUB_BOOTSTRAP_TOKEN"), "relay enrollment token")
	dataDir := fs.String("data-dir", os.Getenv("SHOAL_HUB_DATA_DIR"), "directory for the hub CA and capability key")
	ttl := fs.Duration("cert-ttl", envDuration("SHOAL_HUB_CERT_TTL", 24*time.Hour), "client certificate lifetime")
	names := fs.String("names", os.Getenv("SHOAL_HUB_SERVER_NAMES"), "comma-separated extra TLS DNS names or IPs")
	oidcIssuer := fs.String("oidc-issuer", os.Getenv("SHOAL_HUB_OIDC_ISSUER"), "OIDC issuer URL (optional)")
	oidcAudience := fs.String("oidc-audience", os.Getenv("SHOAL_HUB_OIDC_AUDIENCE"), "OIDC audience (optional)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*dsn) == "" {
		fmt.Fprintln(os.Stderr, "hub: SHOAL_HUB_DATABASE_URL or -db is required")
		return 2
	}
	if strings.TrimSpace(*bootstrap) == "" {
		fmt.Fprintln(os.Stderr, "hub: SHOAL_HUB_BOOTSTRAP_TOKEN or -bootstrap-token is required")
		return 2
	}
	log := newLogger(envOr("SHOAL_LOG_LEVEL", "info"))
	dbCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	store, err := hub.OpenPostgres(dbCtx, strings.TrimSpace(*dsn))
	cancel()
	if err != nil {
		fmt.Fprintf(os.Stderr, "hub: database: %v\n", err)
		return 1
	}
	defer store.Close()
	h, err := hub.New(hub.Config{
		Store:          store,
		APIToken:       strings.TrimSpace(*token),
		BootstrapToken: strings.TrimSpace(*bootstrap),
		DataDir:        strings.TrimSpace(*dataDir),
		CertTTL:        *ttl,
		Version:        Version,
		ServerNames:    append(namesFromAddr(*addr), splitCSV(*names)...),
		Logger:         log,
		OIDCIssuer:     strings.TrimSpace(*oidcIssuer),
		OIDCAudience:   strings.TrimSpace(*oidcAudience),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "hub: %v\n", err)
		return 1
	}
	ctx, stop := notifyContext(context.Background())
	defer stop()
	log.Info("shoal hub listening", "addr", *addr)
	if err := h.ListenAndServe(ctx, *addr); err != nil {
		fmt.Fprintf(os.Stderr, "hub: %v\n", err)
		return 1
	}
	return 0
}

func namesFromAddr(addr string) []string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	host = strings.Trim(host, "[]")
	switch host {
	case "", "0.0.0.0", "::":
		return nil
	default:
		return []string{host}
	}
}

func splitCSV(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func envDuration(key string, def time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return def
	}
	return d
}
