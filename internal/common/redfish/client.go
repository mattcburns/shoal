// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mattcburns/shoal/internal/common/netvrf"
	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
	"github.com/mattcburns/shoal/internal/common/tlsutil"
)

const (
	bootOverrideOnce       = "Once"
	bootOverrideContinuous = "Continuous"
	bootOverrideDisabled   = "Disabled"

	bootTargetHdd = "Hdd"
)

type client struct {
	cfg      Config
	profiles *profiles.Registry
	mu       sync.Mutex
	api      *rfAPI
	httpCli  *http.Client
	root     rfServiceRoot
	opened   bool
}

func NewBMC(cfg Config) (BMC, error) {
	if cfg.BaseURL == "" {
		return nil, fmt.Errorf("redfish: empty BaseURL")
	}
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = 1
	}
	if cfg.RequestTimeout <= 0 {
		cfg.RequestTimeout = 30 * time.Second
	}
	if cfg.AuthMode == "" {
		cfg.AuthMode = "basic"
	}
	reg := cfg.VendorProfiles
	if reg == nil {
		reg = profiles.DefaultRegistry()
	}
	return &client{cfg: cfg, profiles: reg}, nil
}

func (c *client) Open(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.opened && c.api != nil {
		return nil
	}

	httpClient, err := c.httpClient()
	if err != nil {
		return err
	}
	httpClient.Timeout = c.cfg.RequestTimeout

	basicAuth := strings.EqualFold(c.cfg.AuthMode, "basic")
	api, err := newRFAPI(httpClient, c.cfg.BaseURL, c.cfg.Username, c.cfg.Password, basicAuth, c.cfg.MaxConcurrent)
	if err != nil {
		closeIdle(httpClient)
		return err
	}

	var root rfServiceRoot
	if err := api.getJSON(ctx, "/redfish/v1/", &root); err != nil {
		closeIdle(httpClient)
		return fmt.Errorf("redfish: connect: %w", err)
	}

	if !basicAuth && c.cfg.Username != "" {
		if err := api.createSession(ctx, root.Links.Sessions.ODataID, c.cfg.Username, c.cfg.Password); err != nil {
			closeIdle(httpClient)
			return fmt.Errorf("redfish: connect: %w", err)
		}
	}

	c.api = api
	c.httpCli = httpClient
	c.root = root
	c.opened = true
	return nil
}

func closeIdle(hc *http.Client) {
	if hc == nil {
		return
	}
	if tr, ok := hc.Transport.(*http.Transport); ok {
		tr.CloseIdleConnections()
	}
}

func (c *client) httpClient() (*http.Client, error) {
	baseTr, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, fmt.Errorf("redfish: unexpected default transport type %T", http.DefaultTransport)
	}
	transport := baseTr.Clone()
	pqcMode, err := tlsutil.ParsePQCMode(c.cfg.TLSPQCMode)
	if err != nil {
		return nil, fmt.Errorf("redfish: %w", err)
	}
	tlsOpts := tlsutil.ClientOptions{
		Surface:            "redfish",
		Mode:               pqcMode,
		CAFile:             c.cfg.CAFile,
		CADir:              c.cfg.CADir,
		InsecureSkipVerify: c.cfg.InsecureSkipVerify,
		IncludeSystemRoots: true,
	}
	tlsCfg, err := tlsutil.ClientConfig(tlsOpts)
	if err != nil {
		return nil, fmt.Errorf("redfish: %w", err)
	}
	transport.TLSClientConfig = tlsCfg
	if err := netvrf.ConfigureTransport(transport, c.cfg.VRF); err != nil {
		return nil, fmt.Errorf("redfish: %w", err)
	}
	return &http.Client{Transport: transport}, nil
}

func (c *client) Close(ctx context.Context) error {
	c.mu.Lock()
	api := c.api
	hc := c.httpCli
	c.api = nil
	c.httpCli = nil
	c.opened = false
	c.mu.Unlock()
	if api != nil {
		lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		api.logout(lctx)
		cancel()
	}
	closeIdle(hc)
	return nil
}

func (c *client) apiClient() (*rfAPI, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.opened || c.api == nil {
		return nil, fmt.Errorf("redfish: not open")
	}
	return c.api, nil
}

func (c *client) managers(ctx context.Context) ([]*rfManager, error) {
	api, err := c.apiClient()
	if err != nil {
		return nil, err
	}
	return fetchCollection[rfManager](ctx, api, c.root.Managers.ODataID)
}

func (c *client) chassisList(ctx context.Context) ([]*rfChassis, error) {
	api, err := c.apiClient()
	if err != nil {
		return nil, err
	}
	return fetchCollection[rfChassis](ctx, api, c.root.Chassis.ODataID)
}

func (c *client) managerNetworkProtocol(ctx context.Context, m *rfManager) (*rfNetworkProtocolSettings, error) {
	api, err := c.apiClient()
	if err != nil {
		return nil, err
	}
	return fetchOne[rfNetworkProtocolSettings](ctx, api, m.NetworkProtocol.ODataID)
}

func (c *client) ServiceRoot(_ context.Context) (ServiceRoot, error) {
	if _, err := c.apiClient(); err != nil {
		return ServiceRoot{}, err
	}
	return ServiceRoot{
		Name:           c.root.Name,
		RedfishVersion: c.root.RedfishVersion,
		UUID:           c.root.UUID,
		SystemsURL:     c.root.Systems.ODataID,
		ManagersURL:    c.root.Managers.ODataID,
	}, nil
}

func (c *client) ListSystems(ctx context.Context) ([]SystemInfo, error) {
	api, err := c.apiClient()
	if err != nil {
		return nil, err
	}
	systems, err := fetchCollection[rfComputerSystem](ctx, api, c.root.Systems.ODataID)
	if err != nil {
		return nil, fmt.Errorf("redfish: systems: %w", err)
	}
	out := make([]SystemInfo, 0, len(systems))
	for _, s := range systems {
		out = append(out, mapSystem(s))
	}
	return out, nil
}

func (c *client) GetSystem(ctx context.Context, systemID string) (SystemInfo, error) {
	systems, err := c.ListSystems(ctx)
	if err != nil {
		return SystemInfo{}, err
	}
	if systemID == "" {
		if len(systems) == 0 {
			return SystemInfo{}, fmt.Errorf("redfish: no systems")
		}
		if len(systems) > 1 {
			return SystemInfo{}, fmt.Errorf("redfish: multiple systems; specify system id or name")
		}
		return systems[0], nil
	}
	for _, s := range systems {
		if s.ID == systemID || s.Name == systemID || strings.HasSuffix(s.ODataID, "/"+systemID) {
			return s, nil
		}
	}
	return SystemInfo{}, fmt.Errorf("redfish: system %q not found", systemID)
}

func mapSystem(s *rfComputerSystem) SystemInfo {
	return SystemInfo{
		ID:           s.ID,
		Name:         s.Name,
		UUID:         s.UUID,
		Serial:       s.SerialNumber,
		Model:        s.Model,
		Manufacturer: s.Manufacturer,
		PowerState:   s.PowerState,
		ODataID:      s.ODataID,
	}
}

func (c *client) computerSystem(ctx context.Context, systemID string) (*rfComputerSystem, error) {
	api, err := c.apiClient()
	if err != nil {
		return nil, err
	}
	systems, err := fetchCollection[rfComputerSystem](ctx, api, c.root.Systems.ODataID)
	if err != nil {
		return nil, fmt.Errorf("redfish: systems: %w", err)
	}
	if systemID == "" {
		if len(systems) == 0 {
			return nil, fmt.Errorf("redfish: no systems")
		}
		if len(systems) > 1 {
			return nil, fmt.Errorf("redfish: multiple systems; specify system id or name")
		}
		return systems[0], nil
	}
	for _, s := range systems {
		if s.ID == systemID || s.Name == systemID || strings.HasSuffix(s.ODataID, "/"+systemID) {
			return s, nil
		}
	}
	return nil, fmt.Errorf("redfish: system %q not found", systemID)
}

func (c *client) GetBoot(ctx context.Context, systemID string) (BootInfo, error) {
	sys, err := c.computerSystem(ctx, systemID)
	if err != nil {
		return BootInfo{}, err
	}
	f := sys.bootFields()
	return BootInfo{
		OverrideEnabled: f.BootSourceOverrideEnabled,
		OverrideTarget:  f.BootSourceOverrideTarget,
	}, nil
}

func (c *client) setBoot(ctx context.Context, sys *rfComputerSystem, enabled, target string) error {
	api, err := c.apiClient()
	if err != nil {
		return err
	}
	boot := map[string]any{
		"BootSourceOverrideEnabled": enabled,
		"BootSourceOverrideTarget":  target,
	}
	resp, err := api.Patch(ctx, sys.ODataID, map[string]any{"Boot": boot})
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}

func (c *client) vendorRegistry() *profiles.Registry {
	if c.profiles != nil {
		return c.profiles
	}
	return profiles.DefaultRegistry()
}

func (c *client) matchProfile(sys *rfComputerSystem, managers []*rfManager) (res profiles.MatchResult, vendor VendorID) {
	fp := fingerprintFromResources(sys, managers)
	res = c.vendorRegistry().Match(fp)
	return res, vendorIDForProfile(res.Profile)
}

func fingerprintFromResources(sys *rfComputerSystem, managers []*rfManager) profiles.Fingerprint {
	var fp profiles.Fingerprint
	oemSet := make(map[string]bool)
	if sys != nil {
		fp.Manufacturer = sys.Manufacturer
		fp.Model = sys.Model
		for k := range sys.Oem {
			if !strings.HasPrefix(k, "@") {
				oemSet[k] = true
			}
		}
	}
	for _, m := range managers {
		if m == nil {
			continue
		}
		if m.Name != "" {
			fp.ManagerNames = append(fp.ManagerNames, m.Name)
		}
		if m.Model != "" {
			fp.ManagerModels = append(fp.ManagerModels, m.Model)
		}
		if m.ID != "" {
			fp.ManagerIDs = append(fp.ManagerIDs, m.ID)
		}
		for k := range m.Oem {
			if !strings.HasPrefix(k, "@") {
				oemSet[k] = true
			}
		}
	}
	for k := range oemSet {
		fp.OEMKeys = append(fp.OEMKeys, k)
	}
	slices.Sort(fp.OEMKeys)
	return fp
}

func vendorIDForProfile(p profiles.Profile) VendorID {
	switch strings.ToLower(strings.TrimSpace(p.VendorHint)) {
	case "dell":
		return VendorDell
	case "hpe":
		return VendorHPE
	case "supermicro":
		return VendorSupermicro
	default:
		return VendorUnknown
	}
}

func (c *client) SetBootOverrideOnceCD(ctx context.Context, systemID string) error {
	sys, err := c.computerSystem(ctx, systemID)
	if err != nil {
		return err
	}
	cur, err := c.GetBoot(ctx, systemID)
	if err != nil {
		return err
	}
	managers, _ := c.managers(ctx)
	match, _ := c.matchProfile(sys, managers)
	actions := match.Profile.Boot.OneTimeCD
	if len(actions) == 0 {
		actions = []profiles.BootAction{{
			Kind:    "system_boot_override",
			Enabled: bootOverrideOnce,
			Targets: []string{"Cd"},
		}}
	}
	return c.executeBootActions(ctx, sys, managers, actions, cur)
}

func (c *client) SetBootOverrideOncePXE(ctx context.Context, systemID string) error {
	sys, err := c.computerSystem(ctx, systemID)
	if err != nil {
		return err
	}
	cur, err := c.GetBoot(ctx, systemID)
	if err != nil {
		return err
	}
	managers, _ := c.managers(ctx)
	match, _ := c.matchProfile(sys, managers)
	actions := match.Profile.Boot.OneTimePXE
	if len(actions) == 0 {
		actions = []profiles.BootAction{{
			Kind:    "system_boot_override",
			Enabled: bootOverrideOnce,
			Targets: []string{"Pxe"},
		}}
	}
	return c.executeBootActions(ctx, sys, managers, actions, cur)
}

func (c *client) SetBootOverrideOnceBIOSSetup(ctx context.Context, systemID string) error {
	sys, err := c.computerSystem(ctx, systemID)
	if err != nil {
		return err
	}
	cur, err := c.GetBoot(ctx, systemID)
	if err != nil {
		return err
	}
	managers, _ := c.managers(ctx)
	match, _ := c.matchProfile(sys, managers)
	actions := match.Profile.Boot.OneTimeBIOSSetup
	if len(actions) == 0 {
		actions = []profiles.BootAction{{
			Kind:    "system_boot_override",
			Enabled: bootOverrideOnce,
			Targets: []string{"BiosSetup"},
		}}
	}
	return c.executeBootActions(ctx, sys, managers, actions, cur)
}

func (c *client) ClearBootOverride(ctx context.Context, systemID string) error {
	sys, err := c.computerSystem(ctx, systemID)
	if err != nil {
		return err
	}
	cur, err := c.GetBoot(ctx, systemID)
	if err != nil {
		return err
	}
	if (cur.OverrideEnabled == bootOverrideDisabled || cur.OverrideEnabled == "") &&
		(cur.OverrideTarget == bootTargetHdd || cur.OverrideTarget == "") {
		return nil
	}
	managers, _ := c.managers(ctx)
	match, _ := c.matchProfile(sys, managers)
	actions := match.Profile.Boot.Clear
	if len(actions) == 0 {
		actions = []profiles.BootAction{
			{Kind: "system_boot_override", Enabled: bootOverrideDisabled, Targets: []string{bootTargetHdd}},
			{Kind: "system_boot_override", Enabled: bootOverrideContinuous, Targets: []string{bootTargetHdd}},
		}
	}
	if err := c.executeBootActions(ctx, sys, managers, actions, cur); err != nil {
		return fmt.Errorf("redfish: clear boot override: %w", err)
	}
	return nil
}

func (c *client) executeBootActions(ctx context.Context, sys *rfComputerSystem, managers []*rfManager, actions []profiles.BootAction, cur BootInfo) error {
	api, err := c.apiClient()
	if err != nil {
		return err
	}
	var lastErr error
	for _, action := range actions {
		switch action.Kind {
		case "manager_patch":
			for _, m := range managers {
				if m == nil {
					continue
				}
				vars := profiles.TemplateVars{
					System:    sys.ODataID,
					SystemID:  sys.ID,
					Manager:   m.ODataID,
					ManagerID: m.ID,
				}
				for _, tpl := range action.Paths {
					target, ok := profiles.ExpandPath(tpl, vars)
					if !ok {
						continue
					}
					resp, perr := api.Patch(ctx, target, action.Body)
					if perr != nil {
						lastErr = perr
						continue
					}
					code := resp.StatusCode
					_ = resp.Body.Close()
					if code >= 200 && code < 300 {
						return nil
					}
					lastErr = fmt.Errorf("redfish: manager PATCH %s: HTTP %d", target, code)
				}
			}
		case "system_boot_override":
			if cur.OverrideEnabled == action.Enabled && slices.Contains(action.Targets, cur.OverrideTarget) {
				return nil
			}
			for _, target := range action.Targets {
				err := c.setBoot(ctx, sys, action.Enabled, target)
				if err == nil {
					return nil
				}
				lastErr = err
			}
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no boot action succeeded")
	}
	return fmt.Errorf("redfish: set boot override: %w", lastErr)
}

func (c *client) ListVirtualMedia(ctx context.Context, systemID string) ([]VirtualMedia, error) {
	api, err := c.apiClient()
	if err != nil {
		return nil, err
	}
	var out []VirtualMedia

	sys, err := c.computerSystem(ctx, systemID)
	if err == nil {
		vms, vmErr := fetchCollection[rfVirtualMedia](ctx, api, sys.VirtualMedia.ODataID)
		if vmErr == nil {
			for _, vm := range vms {
				out = append(out, mapVM(vm))
			}
		}
		if len(out) > 0 {
			return out, nil
		}
	}

	managers, err := c.managers(ctx)
	if err == nil {
		for _, m := range managers {
			if systemID != "" && m.ID != systemID && m.UUID != systemID {
				continue
			}
			vms, vmErr := fetchCollection[rfVirtualMedia](ctx, api, m.VirtualMedia.ODataID)
			if vmErr != nil {
				continue
			}
			for _, vm := range vms {
				mapped := mapVM(vm)
				dup := false
				for _, existing := range out {
					if existing.URI == mapped.URI {
						dup = true
						break
					}
				}
				if !dup {
					out = append(out, mapped)
				}
			}
		}
	}

	if len(out) == 0 && (systemID == "" || len(managers) == 1) {
		if len(managers) == 0 {
			managers, err = c.managers(ctx)
		}
		if err == nil {
			for _, m := range managers {
				vms, vmErr := fetchCollection[rfVirtualMedia](ctx, api, m.VirtualMedia.ODataID)
				if vmErr != nil {
					continue
				}
				for _, vm := range vms {
					out = append(out, mapVM(vm))
				}
			}
		}
	}

	return out, nil
}

func mapVM(vm *rfVirtualMedia) VirtualMedia {
	m := VirtualMedia{
		URI:      vm.ODataID,
		Name:     vm.Name,
		ID:       vm.ID,
		Image:    vm.Image,
		Inserted: vm.Inserted,
	}
	for _, t := range vm.MediaTypes {
		m.MediaTypes = append(m.MediaTypes, t)
		if t == "CD" || t == "DVD" {
			m.SupportsCD = true
		}
	}
	if len(vm.MediaTypes) == 0 {
		m.SupportsCD = true
	}
	return m
}

func (c *client) virtualMediaByURI(ctx context.Context, mediaURI string) (*rfVirtualMedia, error) {
	api, err := c.apiClient()
	if err != nil {
		return nil, err
	}
	systems, err := fetchCollection[rfComputerSystem](ctx, api, c.root.Systems.ODataID)
	if err == nil {
		for _, s := range systems {
			vms, vmErr := fetchCollection[rfVirtualMedia](ctx, api, s.VirtualMedia.ODataID)
			if vmErr != nil {
				continue
			}
			for _, vm := range vms {
				if vm.ODataID == mediaURI || vm.ID == mediaURI {
					return vm, nil
				}
			}
		}
	}
	managers, err := c.managers(ctx)
	if err == nil {
		for _, m := range managers {
			vms, vmErr := fetchCollection[rfVirtualMedia](ctx, api, m.VirtualMedia.ODataID)
			if vmErr != nil {
				continue
			}
			for _, vm := range vms {
				if vm.ODataID == mediaURI || vm.ID == mediaURI {
					return vm, nil
				}
			}
		}
	}
	return nil, fmt.Errorf("redfish: virtual media %q not found", mediaURI)
}

func (c *client) insertMedia(ctx context.Context, vm *rfVirtualMedia, imageURL string) error {
	api, err := c.apiClient()
	if err != nil {
		return err
	}
	target := vm.Actions.InsertMedia.Target
	if target == "" {
		return fmt.Errorf("redfish: virtual media %q does not support InsertMedia", vm.ODataID)
	}
	payload := map[string]any{
		"Image":          imageURL,
		"Inserted":       true,
		"WriteProtected": true,
	}
	resp, err := api.Post(ctx, target, payload)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}

func (c *client) ejectMedia(ctx context.Context, vm *rfVirtualMedia) error {
	api, err := c.apiClient()
	if err != nil {
		return err
	}
	target := vm.Actions.EjectMedia.Target
	if target == "" {
		return fmt.Errorf("redfish: virtual media %q does not support EjectMedia", vm.ODataID)
	}
	resp, err := api.Post(ctx, target, struct{}{})
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}

func (c *client) InsertVirtualMedia(ctx context.Context, mediaURI, imageURL string) error {
	vm, err := c.virtualMediaByURI(ctx, mediaURI)
	if err != nil {
		return err
	}
	if vm.Inserted {
		if err := c.ejectMedia(ctx, vm); err != nil {
			return fmt.Errorf("redfish: eject before insert: %w", err)
		}
	}
	if err := c.insertMedia(ctx, vm, imageURL); err != nil {
		return fmt.Errorf("redfish: insert media: %w", err)
	}
	return nil
}

func (c *client) EjectVirtualMedia(ctx context.Context, mediaURI string) error {
	vm, err := c.virtualMediaByURI(ctx, mediaURI)
	if err != nil {
		return err
	}
	if !vm.Inserted {
		return nil
	}
	if err := c.ejectMedia(ctx, vm); err != nil {
		return fmt.Errorf("redfish: eject media: %w", err)
	}
	return nil
}

func (c *client) Power(ctx context.Context, systemID, resetType string) error {
	info, err := c.GetSystem(ctx, systemID)
	if err != nil {
		return err
	}
	if resetType == "On" && strings.EqualFold(info.PowerState, "On") {
		resetType = "ForceRestart"
	}
	return c.Reset(ctx, systemID, resetType)
}

var coldPowerCycleDrainDelay = 10 * time.Second

func (c *client) Reset(ctx context.Context, systemID, resetType string) error {
	sys, err := c.computerSystem(ctx, systemID)
	if err != nil {
		return err
	}
	api, err := c.apiClient()
	if err != nil {
		return err
	}
	allowed := sys.Actions.Reset.AllowedResetTypes
	supported := len(allowed) == 0 || slices.Contains(allowed, resetType)
	if resetType == "PowerCycle" {
		if !supported {
			return c.coldPowerCycleFallback(ctx, systemID, api, sys.Actions.Reset.Target)
		}
		resp, postErr := api.Post(ctx, sys.Actions.Reset.Target, map[string]string{"ResetType": resetType})
		if postErr == nil {
			_ = resp.Body.Close()
			return nil
		}
		return c.coldPowerCycleFallback(ctx, systemID, api, sys.Actions.Reset.Target)
	}
	if !supported {
		return fmt.Errorf("redfish: reset type %q is not supported by this service", resetType)
	}
	resp, err := api.Post(ctx, sys.Actions.Reset.Target, map[string]string{"ResetType": resetType})
	if err != nil {
		return fmt.Errorf("redfish: power %s: %w", resetType, err)
	}
	_ = resp.Body.Close()
	return nil
}

func (c *client) coldPowerCycleFallback(ctx context.Context, systemID string, api *rfAPI, target string) error {
	resp, err := api.Post(ctx, target, map[string]string{"ResetType": "ForceOff"})
	if err != nil {
		return fmt.Errorf("redfish: cold power cycle ForceOff: %w", err)
	}
	_ = resp.Body.Close()

	deadline := time.Now().Add(30 * time.Second)
	for {
		info, gerr := c.GetSystem(ctx, systemID)
		if gerr == nil && strings.EqualFold(info.PowerState, "Off") {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("redfish: cold power cycle timed out waiting for Off")
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("redfish: cold power cycle wait Off: %w", ctx.Err())
		case <-time.After(250 * time.Millisecond):
		}
	}

	if coldPowerCycleDrainDelay > 0 {
		select {
		case <-ctx.Done():
			return fmt.Errorf("redfish: cold power cycle drain: %w", ctx.Err())
		case <-time.After(coldPowerCycleDrainDelay):
		}
	}

	onResp, err := api.Post(ctx, target, map[string]string{"ResetType": "On"})
	if err != nil {
		return fmt.Errorf("redfish: cold power cycle On: %w", err)
	}
	_ = onResp.Body.Close()
	return nil
}

func (c *client) CleanupMediaAndBoot(ctx context.Context, systemID string) error {
	var firstErr error
	vms, err := c.ListVirtualMedia(ctx, systemID)
	if err != nil {
		firstErr = err
	} else {
		for _, vm := range vms {
			if !vm.Inserted {
				continue
			}
			if err := c.EjectVirtualMedia(ctx, vm.URI); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	if err := c.ClearBootOverride(ctx, systemID); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

var _ BMC = (*client)(nil)
