// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/mattcburns/shoal/internal/relay"
)

func cmdRelay(args []string) int {
	fs := flag.NewFlagSet("relay", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	hubURL := fs.String("hub-url", os.Getenv("SHOAL_HUB_URL"), "hub https base URL")
	bootstrap := fs.String("bootstrap-token", os.Getenv("SHOAL_HUB_BOOTSTRAP_TOKEN"), "enrollment token")
	caFile := fs.String("ca", os.Getenv("SHOAL_HUB_CA_FILE"), "PEM file of the hub CA")
	siteID := fs.String("site", envOr("SHOAL_SITE_ID", "local"), "site id")
	regionID := fs.String("region", os.Getenv("SHOAL_REGION_ID"), "region id")
	tenantID := fs.String("tenant", envOr("SHOAL_TENANT_ID", "default"), "tenant stamped when a device has none")
	tenants := fs.String("tenants", os.Getenv("SHOAL_SITE_TENANTS"), "comma-separated tenants for the site certificate")
	apiURL := fs.String("api", envOr("SHOAL_RELAY_API_URL", "http://127.0.0.1:8088"), "loopback shoal serve URL")
	token := fs.String("token", os.Getenv("SHOAL_API_TOKEN"), "loopback bearer token")
	certDir := fs.String("cert-dir", os.Getenv("SHOAL_RELAY_CERT_DIR"), "optional client cert cache (not the site data dir)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	caPath := strings.TrimSpace(*caFile)
	if caPath == "" {
		fmt.Fprintln(os.Stderr, "relay: SHOAL_HUB_CA_FILE or -ca is required")
		return 2
	}
	caPEM, err := os.ReadFile(caPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "relay: CA file: %v\n", err)
		return 2
	}
	log := newLogger(envOr("SHOAL_LOG_LEVEL", "info"))
	rel, err := relay.New(relay.Config{
		HubURL:         strings.TrimSpace(*hubURL),
		BootstrapToken: strings.TrimSpace(*bootstrap),
		CACertPEM:      caPEM,
		SiteID:         strings.TrimSpace(*siteID),
		RegionID:       strings.TrimSpace(*regionID),
		TenantID:       strings.TrimSpace(*tenantID),
		Tenants:        splitCSV(*tenants),
		APIURL:         strings.TrimSpace(*apiURL),
		APIToken:       *token,
		CertDir:        strings.TrimSpace(*certDir),
		Version:        Version,
		Logger:         log,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "relay: %v\n", err)
		return 2
	}
	ctx, cancel := notifyContext(context.Background())
	defer cancel()
	log.Info("shoal relay starting", "site_id", strings.TrimSpace(*siteID), "hub", strings.TrimSpace(*hubURL))
	if err := rel.Run(ctx); err != nil && ctx.Err() == nil {
		fmt.Fprintf(os.Stderr, "relay: %v\n", err)
		return 1
	}
	return 0
}
