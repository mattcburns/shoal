// SPDX-License-Identifier: AGPL-3.0-or-later

package sol_test

import (
	"context"
	"testing"

	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/observe/sol"
)

func TestTransportFactoryDispatch(t *testing.T) {
	rfCfg := sol.RedfishSOLConfig{
		NewBMC:  func(redfish.Config) (redfish.BMC, error) { return redfish.NewFake(), nil },
		Secrets: secrets.NewMemory(),
	}
	factory := sol.NewTransportFactory(rfCfg)

	t.Run("redfish_sol dispatches to RedfishTransport", func(t *testing.T) {
		tr := factory(models.WatchSession{Transport: "redfish_sol", Target: "http://bmc"})
		if _, ok := tr.(*sol.RedfishTransport); !ok {
			t.Fatalf("got %T, want *sol.RedfishTransport", tr)
		}
	})

	t.Run("empty transport dispatches to RedfishTransport", func(t *testing.T) {
		tr := factory(models.WatchSession{Target: "http://bmc"})
		if _, ok := tr.(*sol.RedfishTransport); !ok {
			t.Fatalf("got %T, want *sol.RedfishTransport", tr)
		}
	})

	t.Run("unknown transport errors", func(t *testing.T) {
		for _, name := range []string{"bogus", "ipmi_sol", "libvirt"} {
			tr := factory(models.WatchSession{Transport: name, Target: "x"})
			if _, ok := tr.(*sol.RedfishTransport); ok {
				t.Fatalf("%q must not route to RedfishTransport", name)
			}
			if _, err := tr.Open(context.Background(), "x"); err == nil {
				t.Fatalf("expected Open to error for %q", name)
			}
		}
	})
}
