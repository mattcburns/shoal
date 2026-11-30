// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/mattcburns/shoal/internal/route"
)

func cmdRoute(args []string) int {
	fs := flag.NewFlagSet("route", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	addr := fs.String("addr", envOr("SHOAL_ROUTER_ADDR", ":8444"), "listen address")
	rawUp := fs.String("upstreams", os.Getenv("SHOAL_ROUTER_UPSTREAMS"), "region=https://hub pairs, comma-separated")
	token := fs.String("token", os.Getenv("SHOAL_ROUTER_TOKEN"), "optional bearer required by this front")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	ups, err := parseUpstreams(*rawUp)
	if err != nil {
		fmt.Fprintf(os.Stderr, "route: %v\n", err)
		return 2
	}
	log := newLogger(envOr("SHOAL_LOG_LEVEL", "info"))
	rt, err := route.New(route.Config{
		Upstreams: ups,
		Token:     strings.TrimSpace(*token),
		Logger:    log,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "route: %v\n", err)
		return 2
	}
	ctx, stop := notifyContext(context.Background())
	defer stop()
	log.Info("shoal route listening", "addr", *addr)
	if err := rt.ListenAndServe(ctx, *addr); err != nil {
		fmt.Fprintf(os.Stderr, "route: %v\n", err)
		return 1
	}
	return 0
}

func parseUpstreams(raw string) ([]route.Upstream, error) {
	var out []route.Upstream
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		region, u, ok := strings.Cut(part, "=")
		if !ok || strings.TrimSpace(region) == "" || strings.TrimSpace(u) == "" {
			return nil, fmt.Errorf("upstream %q must be region=url", part)
		}
		out = append(out, route.Upstream{Region: strings.TrimSpace(region), URL: strings.TrimSpace(u)})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("SHOAL_ROUTER_UPSTREAMS or -upstreams is required")
	}
	return out, nil
}
