// SPDX-License-Identifier: AGPL-3.0-or-later

package poll

import (
	"context"
	"errors"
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

func (w *selWindow) has(key string) bool {
	if w == nil {
		return false
	}
	_, ok := w.set[key]
	return ok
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
	cfg     redfish.Config
	bmc     redfish.BMC
	inUse   int
	evicted bool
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
	closed     bool
	targets    map[string]Target
	seenSEL    map[string]*selWindow
	lastPower  map[string]string
	lastPoll   map[string]time.Time
	alertState map[string]string
	failStreak map[string]int
	removedGen map[string]uint64
	inFlight   map[string]bool
	queued     map[string]bool
	flightDone map[string]chan struct{}
	clients    map[string]*cachedBMC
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
		removedGen:    make(map[string]uint64),
		inFlight:      make(map[string]bool),
		queued:        make(map[string]bool),
		flightDone:    make(map[string]chan struct{}),
		clients:       make(map[string]*cachedBMC),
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
	var toClose redfish.BMC
	if existed && !sameBMCConfig(prev.BMC, t.BMC) {
		if c, ok := p.clients[t.DeviceID]; ok {
			delete(p.clients, t.DeviceID)
			toClose = markEvictedLocked(c)
		}
	}
	p.mu.Unlock()
	if toClose != nil {
		_ = toClose.Close(context.WithoutCancel(ctx))
	}
	return nil
}

func markEvictedLocked(c *cachedBMC) redfish.BMC {
	if c == nil {
		return nil
	}
	c.evicted = true
	if c.inUse == 0 {
		return c.bmc
	}
	return nil
}

func sameBMCConfig(a, b redfish.Config) bool {
	return a.BaseURL == b.BaseURL &&
		a.Username == b.Username &&
		a.Password == b.Password &&
		a.AuthMode == b.AuthMode &&
		a.InsecureSkipVerify == b.InsecureSkipVerify &&
		a.TLSPQCMode == b.TLSPQCMode &&
		a.CAFile == b.CAFile &&
		a.CADir == b.CADir &&
		a.VRF == b.VRF &&
		a.RequestTimeout == b.RequestTimeout &&
		a.MaxConcurrent == b.MaxConcurrent &&
		a.SSHHostKeyFingerprint == b.SSHHostKeyFingerprint &&
		a.SSHStrictHostKey == b.SSHStrictHostKey &&
		a.SSHRequirePQKEX == b.SSHRequirePQKEX &&
		a.VendorProfiles == b.VendorProfiles
}

func (p *Poller) RemoveTarget(ctx context.Context, deviceID string) {
	p.mu.Lock()
	p.removedGen[deviceID]++
	delete(p.targets, deviceID)
	delete(p.seenSEL, deviceID)
	delete(p.lastPower, deviceID)
	delete(p.lastPoll, deviceID)
	delete(p.failStreak, deviceID)
	delete(p.queued, deviceID)
	var toClose redfish.BMC
	if c, ok := p.clients[deviceID]; ok {
		delete(p.clients, deviceID)
		toClose = markEvictedLocked(c)
	}
	p.mu.Unlock()
	if toClose != nil {
		_ = toClose.Close(context.WithoutCancel(ctx))
	}
}

func (p *Poller) Close(ctx context.Context) {
	p.mu.Lock()
	p.closed = true
	clients := p.clients
	p.clients = make(map[string]*cachedBMC)
	var toClose []redfish.BMC
	for _, c := range clients {
		if b := markEvictedLocked(c); b != nil {
			toClose = append(toClose, b)
		}
	}
	p.mu.Unlock()
	bg := context.WithoutCancel(ctx)
	for _, b := range toClose {
		_ = b.Close(bg)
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
	SELNew           int
	SensorsWritten   int
	FirmwareWritten  int
	InventoryWritten int
	PowerState       string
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

func (p *Poller) acquireSem(ctx context.Context) (chan struct{}, error) {
	p.mu.Lock()
	if p.MaxConcurrent <= 0 {
		p.MaxConcurrent = DefaultMaxConcurrent
	}
	if p.sem == nil {
		p.sem = make(chan struct{}, p.MaxConcurrent)
	}
	sem := p.sem
	p.mu.Unlock()

	select {
	case sem <- struct{}{}:
		return sem, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (p *Poller) acquireBMC(ctx context.Context, t Target, gen uint64) (*cachedBMC, error) {
	p.mu.Lock()
	if c, ok := p.clients[t.DeviceID]; ok && c != nil && !c.evicted && sameBMCConfig(c.cfg, t.BMC) {
		c.inUse++
		p.mu.Unlock()
		return c, nil
	}
	var stale redfish.BMC
	if c, ok := p.clients[t.DeviceID]; ok {
		delete(p.clients, t.DeviceID)
		stale = markEvictedLocked(c)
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
	if p.closed || p.removedGen[t.DeviceID] != gen {
		p.mu.Unlock()
		entry := &cachedBMC{cfg: t.BMC, bmc: bmc, inUse: 1, evicted: true}
		return entry, nil
	}
	if existing, ok := p.clients[t.DeviceID]; ok && existing != nil && !existing.evicted {
		if sameBMCConfig(existing.cfg, t.BMC) {
			existing.inUse++
			p.mu.Unlock()
			_ = bmc.Close(context.WithoutCancel(ctx))
			return existing, nil
		}
		delete(p.clients, t.DeviceID)
		stale = markEvictedLocked(existing)
	}
	entry := &cachedBMC{cfg: t.BMC, bmc: bmc, inUse: 1}
	p.clients[t.DeviceID] = entry
	p.mu.Unlock()
	if stale != nil {
		_ = stale.Close(context.WithoutCancel(ctx))
	}
	return entry, nil
}

func (p *Poller) releaseBMC(ctx context.Context, deviceID string, c *cachedBMC, evict bool) {
	if c == nil {
		return
	}
	p.mu.Lock()
	if c.inUse > 0 {
		c.inUse--
	}
	if evict {
		c.evicted = true
		if p.clients[deviceID] == c {
			delete(p.clients, deviceID)
		}
	}
	var toClose redfish.BMC
	if c.evicted && c.inUse == 0 {
		toClose = c.bmc
	}
	p.mu.Unlock()
	if toClose != nil {
		_ = toClose.Close(context.WithoutCancel(ctx))
	}
}

func (p *Poller) PollOnce(ctx context.Context, t Target) (Result, error) {
	if p.Store == nil {
		return Result{}, fmt.Errorf("poll: telemetry store not configured")
	}
	if t.DeviceID == "" || t.BMC.BaseURL == "" {
		return Result{}, fmt.Errorf("poll: incomplete target")
	}

	if err := p.beginFlight(ctx, t.DeviceID); err != nil {
		return Result{}, err
	}
	defer p.endFlight(t.DeviceID)

	sem, err := p.acquireSem(ctx)
	if err != nil {
		return Result{}, err
	}
	defer func() { <-sem }()

	p.mu.Lock()
	gen := p.removedGen[t.DeviceID]
	p.mu.Unlock()

	entry, err := p.acquireBMC(ctx, t, gen)
	if err != nil {
		if ctx.Err() == nil && !errors.Is(err, context.Canceled) {
			p.recordPoll(t.DeviceID, gen, err)
		}
		return Result{}, err
	}
	evictClient := false
	defer func() { p.releaseBMC(ctx, t.DeviceID, entry, evictClient) }()
	bmc := entry.bmc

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

	if selErr != nil || sensErr != nil || fwErr != nil || sysErr != nil {
		evictClient = true
	}

	p.mu.Lock()
	var seen *selWindow
	if p.removedGen[t.DeviceID] == gen {
		if p.seenSEL[t.DeviceID] == nil {
			p.seenSEL[t.DeviceID] = newSELWindow(p.SELSeenCap)
		}
		seen = p.seenSEL[t.DeviceID]
	}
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
		alreadySeen := seen != nil && seen.has(key)
		p.mu.Unlock()
		if alreadySeen {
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
		p.mu.Lock()
		if p.removedGen[t.DeviceID] == gen && seen != nil {
			seen.add(key)
		}
		p.mu.Unlock()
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
		p.checkSensorThreshold(ctx, t.DeviceID, name, s)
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

	if ic, ok := bmc.(redfish.InventoryClient); ok {
		if inv, ierr := ic.CollectInventory(ctx, t.SystemID); ierr == nil {
			for kind, data := range inv {
				if werr := p.Store.WriteInventory(ctx, telemetry.InventorySnapshot{
					DeviceID: t.DeviceID,
					Kind:     kind,
					TS:       now,
					Data:     data,
				}); werr != nil {
					p.Log.Warn("poll write inventory", "device_id", t.DeviceID, "kind", kind, "err", werr.Error())
					continue
				}
				out.InventoryWritten++
			}
		}
	}

	if sysErr == nil && strings.TrimSpace(sys.PowerState) != "" {
		out.PowerState = sys.PowerState
		prevPower := ""
		p.mu.Lock()
		if p.removedGen[t.DeviceID] == gen {
			if p.lastPower == nil {
				p.lastPower = make(map[string]string)
			}
			prevPower = p.lastPower[t.DeviceID]
			p.lastPower[t.DeviceID] = sys.PowerState
		}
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
	if ctx.Err() == nil && !errors.Is(pollErr, context.Canceled) {
		p.recordPoll(t.DeviceID, gen, pollErr)
	}
	return out, pollErr
}

func (p *Poller) recordPoll(deviceID string, gen uint64, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.removedGen[deviceID] != gen {
		return
	}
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
	p.mu.Lock()
	if p.IdleInterval <= 0 {
		p.IdleInterval = DefaultIdleInterval
	}
	if p.WatchInterval <= 0 {
		p.WatchInterval = DefaultWatchInterval
	}
	watchInterval := p.WatchInterval
	workers := p.MaxConcurrent
	if workers <= 0 {
		workers = DefaultMaxConcurrent
	}
	p.closed = false
	p.mu.Unlock()

	defer p.Close(ctx)

	queue := make(chan Target, max(workers*4, 64))
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for t := range queue {
				if ctx.Err() != nil {
					p.clearQueued(t.DeviceID)
					continue
				}
				_, err := p.PollOnce(ctx, t)
				p.clearQueued(t.DeviceID)
				if err != nil && ctx.Err() == nil {
					p.Log.Warn("poll once failed", "device_id", t.DeviceID, "err", err.Error())
				}
			}
		})
	}

	dispatch := func() {
		now := time.Now()
		for _, t := range p.Targets() {
			if ctx.Err() != nil {
				return
			}
			if !p.tryReserveQueue(t, now) {
				continue
			}
			select {
			case queue <- t:
			default:
				p.clearQueued(t.DeviceID)
			}
		}
	}

	ticker := time.NewTicker(watchInterval)
	defer ticker.Stop()

	dispatch()
	for {
		select {
		case <-ctx.Done():
			close(queue)
			wg.Wait()
			return
		case <-ticker.C:
			dispatch()
		}
	}
}

func (p *Poller) tryReserveQueue(t Target, now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.inFlight[t.DeviceID] || p.queued[t.DeviceID] {
		return false
	}
	interval := p.intervalForLocked(t.DeviceID)
	if streak := p.failStreak[t.DeviceID]; streak > 0 {
		backoff := p.backoffLocked(streak)
		if backoff > interval {
			interval = backoff
		}
	}
	if t0, ok := p.lastPoll[t.DeviceID]; ok && now.Sub(t0) < interval {
		return false
	}
	if p.queued == nil {
		p.queued = make(map[string]bool)
	}
	p.queued[t.DeviceID] = true
	return true
}

func (p *Poller) clearQueued(deviceID string) {
	p.mu.Lock()
	delete(p.queued, deviceID)
	p.mu.Unlock()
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

func (p *Poller) checkSensorThreshold(ctx context.Context, deviceID, sensorName string, s redfish.SensorSample) {
	if p.EventLog == nil {
		return
	}
	sev := ""
	reason := ""
	switch strings.ToLower(strings.TrimSpace(s.Status)) {
	case "critical":
		sev = eventlog.SeverityCritical
		reason = "status=Critical"
	case "warning", "warn":
		sev = eventlog.SeverityWarn
		reason = "status=Warning"
	}
	unit := strings.ToLower(strings.TrimSpace(s.Units))
	if sev == "" && s.HasReading && (unit == "cel" || unit == "c" || unit == "°c" || strings.EqualFold(s.Kind, "temperature")) {
		if s.Reading > 85 {
			sev = eventlog.SeverityCritical
			reason = fmt.Sprintf("temperature %.1f exceeds critical threshold 85C", s.Reading)
		}
	}
	if sev == "" && strings.EqualFold(s.Kind, "power") && s.Status != "" && !strings.EqualFold(s.Status, "ok") {
		sev = eventlog.SeverityWarn
		reason = "power sensor status=" + s.Status
	}

	key := deviceID + "/" + sensorName
	p.mu.Lock()
	if p.alertState == nil {
		p.alertState = make(map[string]string)
	}
	prev := p.alertState[key]
	if sev == "" {
		delete(p.alertState, key)
		p.mu.Unlock()
		return
	}
	if prev == sev {
		p.mu.Unlock()
		return
	}
	p.alertState[key] = sev
	p.mu.Unlock()

	data := map[string]any{
		"sensor": sensorName,
		"kind":   s.Kind,
		"status": s.Status,
		"unit":   s.Units,
		"reason": reason,
	}
	if s.HasReading {
		data["value"] = s.Reading
	}
	_, _ = p.EventLog.Append(ctx, eventlog.Event{
		DeviceID: deviceID,
		Source:   "bmc",
		Type:     "bmc.sensor_threshold",
		Severity: sev,
		Summary:  fmt.Sprintf("sensor %s threshold alert: %s", sensorName, reason),
		Data:     data,
	})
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
