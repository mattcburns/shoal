// SPDX-License-Identifier: AGPL-3.0-or-later

package poll

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/telemetry"
)

const (
	DefaultIdleInterval  = 5 * time.Minute
	DefaultWatchInterval = 30 * time.Second
	DefaultMaxConcurrent = 1
	DefaultSELMaxEntries = 100
	DefaultSELSeenCap    = 500
	DefaultBackoffCap    = 15 * time.Minute
)

type Target struct {
	DeviceID string
	BMC      redfish.Config
	SystemID string
}

type WatchChecker interface {
	HasWatch(deviceID string) bool
}

type selWindow struct {
	cap  int
	keys []string
	set  map[string]struct{}
}

func newSELWindow(limit int) *selWindow {
	if limit <= 0 {
		limit = DefaultSELSeenCap
	}
	return &selWindow{cap: limit, set: make(map[string]struct{})}
}

func (w *selWindow) add(key string) bool {
	if w == nil {
		return true
	}
	if _, ok := w.set[key]; ok {
		return false
	}
	if len(w.keys) >= w.cap {
		old := w.keys[0]
		copy(w.keys, w.keys[1:])
		w.keys = w.keys[:len(w.keys)-1]
		delete(w.set, old)
	}
	w.keys = append(w.keys, key)
	w.set[key] = struct{}{}
	return true
}

type cachedBMC struct {
	cfg redfish.Config
	bmc redfish.BMC
}

type Poller struct {
	Log      *slog.Logger
	Store    telemetry.Store
	NewBMC   redfish.Factory
	EventLog eventlog.Store
	Watching WatchChecker

	IdleInterval  time.Duration
	WatchInterval time.Duration
	MaxConcurrent int
	SELMaxEntries int
	SELSeenCap    int
	BackoffCap    time.Duration

	mu         sync.Mutex
	targets    map[string]Target
	seenSEL    map[string]*selWindow
	lastPower  map[string]string
	lastPoll   map[string]time.Time
	failStreak map[string]int
	inFlight   map[string]bool
	flightDone map[string]chan struct{}
	clients    map[string]cachedBMC
	sem        chan struct{}
}

func New(log *slog.Logger, store telemetry.Store, newBMC redfish.Factory) *Poller {
	if log == nil {
		log = slog.Default()
	}
	if newBMC == nil {
		newBMC = redfish.NewBMC
	}
	p := &Poller{
		Log:           log,
		Store:         store,
		NewBMC:        newBMC,
		IdleInterval:  DefaultIdleInterval,
		WatchInterval: DefaultWatchInterval,
		MaxConcurrent: DefaultMaxConcurrent,
		SELMaxEntries: DefaultSELMaxEntries,
		SELSeenCap:    DefaultSELSeenCap,
		BackoffCap:    DefaultBackoffCap,
		targets:       make(map[string]Target),
		seenSEL:       make(map[string]*selWindow),
		lastPower:     make(map[string]string),
		lastPoll:      make(map[string]time.Time),
		failStreak:    make(map[string]int),
		inFlight:      make(map[string]bool),
		flightDone:    make(map[string]chan struct{}),
		clients:       make(map[string]cachedBMC),
	}
	p.sem = make(chan struct{}, p.MaxConcurrent)
	return p
}

func (p *Poller) SetMaxConcurrent(n int) {
	if n <= 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.MaxConcurrent = n
	p.sem = make(chan struct{}, n)
}

func (p *Poller) SetTarget(ctx context.Context, t Target) error {
	if t.DeviceID == "" {
		return fmt.Errorf("poll: device_id required")
	}
	if t.BMC.BaseURL == "" {
		return fmt.Errorf("poll: bmc base url required")
	}
	p.mu.Lock()
	prev, existed := p.targets[t.DeviceID]
	p.targets[t.DeviceID] = t
	if p.seenSEL[t.DeviceID] == nil {
		p.seenSEL[t.DeviceID] = newSELWindow(p.SELSeenCap)
	}
	var stale redfish.BMC
	if existed && !sameBMCConfig(prev.BMC, t.BMC) {
		if c, ok := p.clients[t.DeviceID]; ok {
			stale = c.bmc
			delete(p.clients, t.DeviceID)
		}
	}
	p.mu.Unlock()
	if stale != nil {
		_ = stale.Close(context.WithoutCancel(ctx))
	}
	return nil
}

func sameBMCConfig(a, b redfish.Config) bool {
	return a.BaseURL == b.BaseURL &&
		a.Username == b.Username &&
		a.Password == b.Password &&
		a.AuthMode == b.AuthMode &&
		a.TLSMode == b.TLSMode &&
		a.TLSPQCMode == b.TLSPQCMode &&
		a.CAFile == b.CAFile &&
		a.VRF == b.VRF
}

func (p *Poller) RemoveTarget(ctx context.Context, deviceID string) {
	p.mu.Lock()
	delete(p.targets, deviceID)
	delete(p.seenSEL, deviceID)
	delete(p.lastPower, deviceID)
	delete(p.lastPoll, deviceID)
	delete(p.failStreak, deviceID)
	cached, ok := p.clients[deviceID]
	if ok {
		delete(p.clients, deviceID)
	}
	p.mu.Unlock()
	if ok && cached.bmc != nil {
		_ = cached.bmc.Close(context.WithoutCancel(ctx))
	}
}

func (p *Poller) Close(ctx context.Context) {
	p.mu.Lock()
	clients := p.clients
	p.clients = make(map[string]cachedBMC)
	p.mu.Unlock()
	for _, c := range clients {
		if c.bmc != nil {
			_ = c.bmc.Close(context.WithoutCancel(ctx))
		}
	}
}

func (p *Poller) Targets() []Target {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]Target, 0, len(p.targets))
	for _, t := range p.targets {
		out = append(out, t)
	}
	return out
}

type Result struct {
	SELNew          int
	SensorsWritten  int
	FirmwareWritten int
	PowerState      string
}

func (p *Poller) beginFlight(ctx context.Context, deviceID string) error {
	for {
		p.mu.Lock()
		if !p.inFlight[deviceID] {
			p.inFlight[deviceID] = true
			p.mu.Unlock()
			return nil
		}
		ch := p.flightDone[deviceID]
		if ch == nil {
			ch = make(chan struct{})
			p.flightDone[deviceID] = ch
		}
		p.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ch:
		}
	}
}

func (p *Poller) endFlight(deviceID string) {
	p.mu.Lock()
	delete(p.inFlight, deviceID)
	if ch := p.flightDone[deviceID]; ch != nil {
		close(ch)
		delete(p.flightDone, deviceID)
	}
	p.mu.Unlock()
}

func (p *Poller) acquireBMC(ctx context.Context, t Target) (redfish.BMC, error) {
	p.mu.Lock()
	if c, ok := p.clients[t.DeviceID]; ok && c.bmc != nil && sameBMCConfig(c.cfg, t.BMC) {
		bmc := c.bmc
		p.mu.Unlock()
		return bmc, nil
	}
	var stale redfish.BMC
	if c, ok := p.clients[t.DeviceID]; ok {
		stale = c.bmc
		delete(p.clients, t.DeviceID)
	}
	p.mu.Unlock()
	if stale != nil {
		_ = stale.Close(context.WithoutCancel(ctx))
	}
	bmc, err := p.NewBMC(t.BMC)
	if err != nil {
		return nil, fmt.Errorf("poll: bmc: %w", err)
	}
	if err := bmc.Open(ctx); err != nil {
		_ = bmc.Close(context.WithoutCancel(ctx))
		return nil, fmt.Errorf("poll: open: %w", err)
	}
	p.mu.Lock()
	if existing, ok := p.clients[t.DeviceID]; ok && existing.bmc != nil && sameBMCConfig(existing.cfg, t.BMC) {
		p.mu.Unlock()
		_ = bmc.Close(context.WithoutCancel(ctx))
		return existing.bmc, nil
	}
	p.clients[t.DeviceID] = cachedBMC{cfg: t.BMC, bmc: bmc}
	p.mu.Unlock()
	return bmc, nil
}

func (p *Poller) PollOnce(ctx context.Context, t Target) (Result, error) {
	if p.Store == nil {
		return Result{}, fmt.Errorf("poll: telemetry store not configured")
	}
	if t.DeviceID == "" || t.BMC.BaseURL == "" {
		return Result{}, fmt.Errorf("poll: incomplete target")
	}
	if p.MaxConcurrent <= 0 {
		p.MaxConcurrent = DefaultMaxConcurrent
	}
	if p.sem == nil {
		p.sem = make(chan struct{}, p.MaxConcurrent)
	}

	if err := p.beginFlight(ctx, t.DeviceID); err != nil {
		return Result{}, err
	}
	defer p.endFlight(t.DeviceID)

	select {
	case p.sem <- struct{}{}:
		defer func() { <-p.sem }()
	case <-ctx.Done():
		return Result{}, ctx.Err()
	}

	bmc, err := p.acquireBMC(ctx, t)
	if err != nil {
		p.recordPoll(t.DeviceID, err)
		return Result{}, err
	}

	maxSEL := p.SELMaxEntries
	if maxSEL <= 0 {
		maxSEL = DefaultSELMaxEntries
	}
	entries, selErr := bmc.ListSEL(ctx, t.SystemID, redfish.SELOptions{MaxEntries: maxSEL})
	if selErr != nil {
		entries = nil
	}
	samples, sensErr := bmc.ListSensors(ctx, t.SystemID)
	if sensErr != nil {
		samples = nil
	}
	fwItems, fwErr := bmc.ListFirmware(ctx)
	if fwErr != nil {
		fwItems = nil
	}
	sys, sysErr := bmc.GetSystem(ctx, t.SystemID)

	p.mu.Lock()
	if p.seenSEL[t.DeviceID] == nil {
		p.seenSEL[t.DeviceID] = newSELWindow(p.SELSeenCap)
	}
	seen := p.seenSEL[t.DeviceID]
	p.mu.Unlock()

	var failN int
	var firstFail error
	out := Result{}
	now := time.Now().UTC()

	for _, e := range entries {
		key := e.ODataID
		if key == "" {
			key = e.ID + "|" + e.Message + "|" + e.Created.UTC().Format(time.RFC3339Nano)
		}
		p.mu.Lock()
		fresh := seen.add(key)
		p.mu.Unlock()
		if !fresh {
			continue
		}
		ev := normalizeSELEntry(t.DeviceID, e)
		if err := p.Store.WriteEvent(ctx, ev); err != nil {
			failN++
			if firstFail == nil {
				firstFail = fmt.Errorf("write event: %w", err)
			}
			p.Log.Warn("poll write event", "device_id", t.DeviceID, "err", err.Error())
			continue
		}
		if p.EventLog != nil {
			sev := eventlog.SeverityInfo
			switch strings.ToLower(ev.Severity) {
			case "critical":
				sev = eventlog.SeverityCritical
			case "error":
				sev = eventlog.SeverityError
			case "warning", "warn":
				sev = eventlog.SeverityWarn
			}
			_, _ = p.EventLog.Append(ctx, eventlog.Event{
				DeviceID: t.DeviceID,
				Source:   "bmc",
				Type:     "bmc.sel_entry",
				Severity: sev,
				Summary:  ev.Message,
				Data: map[string]any{
					"component": ev.Component,
					"severity":  ev.Severity,
				},
			})
		}
		out.SELNew++
	}

	for _, s := range samples {
		name := s.Name
		if name == "" {
			name = s.Kind
		}
		if name == "" {
			failN++
			if firstFail == nil {
				firstFail = fmt.Errorf("sensor sample missing name")
			}
			continue
		}
		row := telemetry.SensorReading{
			DeviceID: t.DeviceID,
			TS:       now,
			Sensor:   name,
			Unit:     s.Units,
			Note:     s.Note,
		}
		if s.HasReading {
			row.Value = new(s.Reading)
		}
		if err := p.Store.WriteSensor(ctx, row); err != nil {
			failN++
			if firstFail == nil {
				firstFail = fmt.Errorf("write sensor: %w", err)
			}
			p.Log.Warn("poll write sensor", "device_id", t.DeviceID, "err", err.Error())
			continue
		}
		out.SensorsWritten++
	}

	for _, fw := range fwItems {
		id := strings.TrimSpace(fw.ID)
		if id == "" {
			id = strings.TrimSpace(fw.Name)
		}
		if id == "" {
			failN++
			if firstFail == nil {
				firstFail = fmt.Errorf("firmware item missing id")
			}
			continue
		}
		row := telemetry.FirmwareComponent{
			DeviceID:     t.DeviceID,
			TS:           now,
			ID:           id,
			Name:         fw.Name,
			Version:      fw.Version,
			Manufacturer: fw.Manufacturer,
			SoftwareID:   fw.SoftwareID,
			Health:       fw.Health,
			Updateable:   fw.Updateable,
			ReleaseDate:  fw.ReleaseDate,
		}
		if err := p.Store.WriteFirmware(ctx, row); err != nil {
			failN++
			if firstFail == nil {
				firstFail = fmt.Errorf("write firmware: %w", err)
			}
			p.Log.Warn("poll write firmware", "device_id", t.DeviceID, "err", err.Error())
			continue
		}
		out.FirmwareWritten++
	}

	if sysErr == nil && strings.TrimSpace(sys.PowerState) != "" {
		out.PowerState = sys.PowerState
		p.mu.Lock()
		if p.lastPower == nil {
			p.lastPower = make(map[string]string)
		}
		prevPower := p.lastPower[t.DeviceID]
		p.lastPower[t.DeviceID] = sys.PowerState
		p.mu.Unlock()
		if p.EventLog != nil && prevPower != "" && !strings.EqualFold(prevPower, sys.PowerState) {
			_, _ = p.EventLog.Append(ctx, eventlog.Event{
				DeviceID: t.DeviceID,
				Source:   "bmc",
				Type:     "bmc.power_changed",
				Severity: eventlog.SeverityInfo,
				Summary:  fmt.Sprintf("BMC power state changed %s -> %s", prevPower, sys.PowerState),
				Data:     map[string]any{"from": prevPower, "to": sys.PowerState},
			})
		}
		if err := p.Store.WritePower(ctx, telemetry.PowerReading{
			DeviceID: t.DeviceID, TS: now, PowerState: sys.PowerState,
		}); err != nil {
			failN++
			if firstFail == nil {
				firstFail = fmt.Errorf("write power: %w", err)
			}
			p.Log.Warn("poll write power", "device_id", t.DeviceID, "err", err.Error())
		}
	}

	p.Log.Info("poll complete",
		"device_id", t.DeviceID,
		"sel_new", out.SELNew,
		"sensors", out.SensorsWritten,
		"firmware", out.FirmwareWritten,
		"power_state", out.PowerState,
		"failures", failN,
		"sel_seen", len(entries),
		"sensor_seen", len(samples),
		"firmware_seen", len(fwItems),
	)
	var pollErr error
	switch {
	case selErr != nil:
		pollErr = fmt.Errorf("poll: list sel: %w", selErr)
	case sensErr != nil:
		pollErr = fmt.Errorf("poll: list sensors: %w", sensErr)
	case fwErr != nil:
		pollErr = fmt.Errorf("poll: list firmware: %w", fwErr)
	case sysErr != nil:
		pollErr = fmt.Errorf("poll: power state: %w", sysErr)
	case failN > 0:
		pollErr = fmt.Errorf("poll: %d item failure(s) after sel_new=%d sensors=%d firmware=%d: %w",
			failN, out.SELNew, out.SensorsWritten, out.FirmwareWritten, firstFail)
	}
	p.recordPoll(t.DeviceID, pollErr)
	return out, pollErr
}

func (p *Poller) recordPoll(deviceID string, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lastPoll == nil {
		p.lastPoll = make(map[string]time.Time)
	}
	if p.failStreak == nil {
		p.failStreak = make(map[string]int)
	}
	p.lastPoll[deviceID] = time.Now()
	if err != nil {
		p.failStreak[deviceID]++
		return
	}
	p.failStreak[deviceID] = 0
}

func (p *Poller) isDue(t Target, now time.Time) bool {
	interval := p.IntervalFor(t.DeviceID)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.inFlight[t.DeviceID] {
		return false
	}
	if streak := p.failStreak[t.DeviceID]; streak > 0 {
		backoff := p.backoffLocked(streak)
		if backoff > interval {
			interval = backoff
		}
	}
	if t0, ok := p.lastPoll[t.DeviceID]; ok && now.Sub(t0) < interval {
		return false
	}
	return true
}

func (p *Poller) backoffLocked(streak int) time.Duration {
	base := p.WatchInterval
	if base <= 0 {
		base = DefaultWatchInterval
	}
	limit := p.BackoffCap
	if limit <= 0 {
		limit = DefaultBackoffCap
	}
	d := base
	for i := 1; i < streak; i++ {
		if d >= limit/2 {
			return limit
		}
		d *= 2
	}
	if d > limit {
		return limit
	}
	return d
}

func (p *Poller) intervalForLocked(deviceID string) time.Duration {
	if p.Watching != nil && p.Watching.HasWatch(deviceID) {
		if p.WatchInterval > 0 {
			return p.WatchInterval
		}
		return DefaultWatchInterval
	}
	if p.IdleInterval > 0 {
		return p.IdleInterval
	}
	return DefaultIdleInterval
}

func (p *Poller) Run(ctx context.Context) {
	if p.IdleInterval <= 0 {
		p.IdleInterval = DefaultIdleInterval
	}
	if p.WatchInterval <= 0 {
		p.WatchInterval = DefaultWatchInterval
	}
	defer p.Close(ctx)
	ticker := time.NewTicker(p.WatchInterval)
	defer ticker.Stop()

	pollAll := func() {
		now := time.Now()
		var due []Target
		for _, t := range p.Targets() {
			if p.isDue(t, now) {
				due = append(due, t)
			}
		}

		var wg sync.WaitGroup
		for _, t := range due {
			if ctx.Err() != nil {
				break
			}
			wg.Add(1)
			go func(t Target) {
				defer wg.Done()
				if _, err := p.PollOnce(ctx, t); err != nil && ctx.Err() == nil {
					p.Log.Warn("poll once failed", "device_id", t.DeviceID, "err", err.Error())
				}
			}(t)
		}
		wg.Wait()
	}

	pollAll()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pollAll()
		}
	}
}

func (p *Poller) IntervalFor(deviceID string) time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.intervalForLocked(deviceID)
}

func (p *Poller) FailStreak(deviceID string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.failStreak[deviceID]
}

func (p *Poller) SeenSELCount(deviceID string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	w := p.seenSEL[deviceID]
	if w == nil {
		return 0
	}
	return len(w.keys)
}
