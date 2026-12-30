// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	logRankVerbose = 0
	logRankNormal  = 1
	logRankSEL     = 2
)

func logServiceRank(ls *rfLogService) int {
	if ls == nil {
		return logRankVerbose
	}
	if ls.LogEntryType == rfSELLogEntryType {
		return logRankSEL
	}
	blob := strings.ToLower(ls.Name + " " + ls.ID + " " + ls.ODataID)
	switch {
	case strings.Contains(blob, "lclog"),
		strings.Contains(blob, "lifecycle"),
		strings.Contains(blob, "faultlist"),
		strings.Contains(blob, "fault-list"):
		return logRankVerbose
	case strings.Contains(blob, "sel"),
		strings.Contains(blob, "systemevent"),
		strings.Contains(blob, "system_event"):
		return logRankSEL
	default:
		return logRankNormal
	}
}

func (c *client) ListSEL(ctx context.Context, systemID string, opts SELOptions) ([]SELEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	api, err := c.apiClient()
	if err != nil {
		return nil, err
	}
	maxEntries := opts.MaxEntries
	if maxEntries <= 0 {
		maxEntries = 200
	}

	var discovered []*rfLogService
	var firstReadErr error
	var sysErr error

	sys, sysErr := c.computerSystem(ctx, systemID)
	if sysErr != nil {
		firstReadErr = sysErr
	} else if sys != nil {
		if services, err := fetchCollection[rfLogService](ctx, api, sys.LogServices.ODataID); err == nil {
			discovered = append(discovered, services...)
		}
	}

	if managers, err := c.managers(ctx); err == nil {
		for _, m := range managers {
			if m == nil {
				continue
			}
			if services, err := fetchCollection[rfLogService](ctx, api, m.LogServices.ODataID); err == nil {
				discovered = append(discovered, services...)
			}
		}
	} else if firstReadErr == nil {
		firstReadErr = fmt.Errorf("redfish: managers: %w", err)
	}

	if chassis, err := c.chassisList(ctx); err == nil {
		for _, ch := range chassis {
			if ch == nil {
				continue
			}
			if services, err := fetchCollection[rfLogService](ctx, api, ch.LogServices.ODataID); err == nil {
				discovered = append(discovered, services...)
			}
		}
	} else if firstReadErr == nil {
		firstReadErr = fmt.Errorf("redfish: chassis: %w", err)
	}

	seen := make(map[string]struct{})
	var out []SELEntry
	logServicesSeen := 0
	entryReadOK := 0
	entryReadFail := 0

	appendEntries := func(logName string, entries []*rfLogEntry) {
		entryReadOK++
		for _, e := range entries {
			if e == nil {
				continue
			}
			if len(out) >= maxEntries {
				return
			}
			se := mapLogEntry(logName, e)
			key := se.ODataID
			if key == "" {
				key = se.ID + "|" + se.Message + "|" + se.Created.String()
			}
			if _, ok := seen[key]; ok {
				continue
			}
			if !opts.Since.IsZero() && !se.Created.IsZero() && se.Created.Before(opts.Since) {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, se)
		}
	}

	readOne := func(ls *rfLogService, allowUnfiltered bool) {
		if ls == nil {
			return
		}
		if err := ctx.Err(); err != nil {
			if firstReadErr == nil {
				firstReadErr = err
			}
			return
		}
		logServicesSeen++
		remain := maxEntries - len(out)
		if remain <= 0 {
			return
		}
		link := ls.Entries.ODataID
		filtered := link
		if link != "" {
			sep := "?"
			if strings.Contains(link, "?") {
				sep = "&"
			}
			filtered = link + sep + "$top=" + strconv.Itoa(remain)
		}
		entries, err := fetchCollection[rfLogEntry](ctx, api, filtered)
		if err != nil && allowUnfiltered {
			entries, err = fetchCollection[rfLogEntry](ctx, api, link)
		}
		if err != nil {
			entryReadFail++
			if firstReadErr == nil {
				firstReadErr = err
			}
			return
		}
		appendEntries(ls.Name, entries)
	}

	for pass := logRankSEL; pass >= logRankVerbose; pass-- {
		if len(out) >= maxEntries {
			break
		}
		if pass == logRankVerbose && len(out) > 0 {
			break
		}
		if err := ctx.Err(); err != nil {
			if firstReadErr == nil {
				firstReadErr = err
			}
			break
		}
		for _, ls := range discovered {
			if logServiceRank(ls) != pass {
				continue
			}
			readOne(ls, pass >= logRankNormal)
			if len(out) >= maxEntries {
				break
			}
		}
	}

	if len(out) > maxEntries {
		out = out[:maxEntries]
	}

	if len(out) == 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if entryReadFail > 0 && logServicesSeen > 0 {
			return nil, fmt.Errorf("redfish: log entry reads failed (%d services, %d read errors): %w",
				logServicesSeen, entryReadFail, firstReadErr)
		}
		if systemID != "" && sysErr != nil {
			return nil, fmt.Errorf("redfish: list SEL: %w", sysErr)
		}
	}
	return out, nil
}

func mapLogEntry(logName string, e *rfLogEntry) SELEntry {
	msg := strings.TrimSpace(e.Message)
	if msg == "" {
		msg = strings.TrimSpace(e.Description)
	}
	if msg == "" {
		msg = e.MessageID
	}
	if msg == "" {
		msg = e.ID
	}
	created := parseRedfishTime(e.Created)
	if created.IsZero() {
		created = parseRedfishTime(e.EventTimestamp)
	}
	return SELEntry{
		ID:         e.ID,
		Message:    msg,
		Severity:   e.Severity,
		EntryType:  e.EntryType,
		Created:    created,
		SensorType: e.SensorType,
		SensorNum:  e.SensorNumber,
		ODataID:    e.ODataID,
		LogService: logName,
	}
}

func parseRedfishTime(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05Z",
		"2006-01-02T15:04:05-07:00",
		"2006-01-02 15:04:05",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

func (c *client) ListSensors(ctx context.Context, systemID string) ([]SensorSample, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	api, err := c.apiClient()
	if err != nil {
		return nil, err
	}
	chassis, chErr := c.chassisList(ctx)
	if len(chassis) == 0 {
		if chErr != nil {
			return nil, fmt.Errorf("redfish: chassis for sensors: %w", chErr)
		}
		return nil, nil
	}
	hostOff := false
	if sys, err := c.computerSystem(ctx, systemID); err == nil && sys != nil {
		hostOff = strings.EqualFold(sys.PowerState, "Off")
	}

	var out []SensorSample
	seen := make(map[string]struct{})
	add := func(s SensorSample) {
		name := strings.TrimSpace(s.Name)
		if name == "" {
			return
		}
		s.Name = name
		key := strings.ToLower(name)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		out = append(out, s)
	}
	for _, ch := range chassis {
		if err := ctx.Err(); err != nil {
			if len(out) > 0 {
				return out, nil
			}
			return nil, err
		}
		if ch == nil {
			continue
		}
		fromSensors := false
		if list, err := fetchCollection[rfSensor](ctx, api, ch.Sensors.ODataID); err == nil {
			for _, s := range list {
				if s == nil {
					continue
				}
				fromSensors = true
				kind := strings.ToLower(s.ReadingType)
				if kind == "" {
					kind = "sensor"
				}
				sample := SensorSample{
					Name:            uniqueSensorName(seen, firstNonEmpty(s.Name, s.ID), s.ID),
					Reading:         s.Reading,
					HasReading:      sensorReporting(s),
					Units:           s.ReadingUnits,
					PhysicalContext: s.PhysicalContext,
					Status:          strings.TrimSpace(s.Status.State),
					Kind:            kind,
				}
				if !sample.HasReading {
					sample.Note = sensorUnavailableNote(s, hostOff)
				}
				add(sample)
			}
		}
		if fromSensors {
			continue
		}
		if thermal, err := fetchOne[rfThermal](ctx, api, ch.Thermal.ODataID); err == nil && thermal != nil {
			for _, t := range thermal.Temperatures {
				add(SensorSample{
					Name:            firstNonEmpty(t.Name, t.MemberID, t.ID),
					Reading:         t.ReadingCelsius,
					HasReading:      true,
					Units:           "Cel",
					PhysicalContext: t.PhysicalContext,
					Kind:            "temperature",
				})
			}
			for _, f := range thermal.Fans {
				units := f.ReadingUnits
				if units == "" {
					units = "RPM"
				}
				add(SensorSample{
					Name:            firstNonEmpty(f.Name, f.MemberID, f.ID),
					Reading:         f.Reading,
					HasReading:      true,
					Units:           units,
					PhysicalContext: f.PhysicalContext,
					Kind:            "fan",
				})
			}
		}
		if power, err := fetchOne[rfPower](ctx, api, ch.Power.ODataID); err == nil && power != nil {
			for _, v := range power.Voltages {
				name := firstNonEmpty(v.Name, v.MemberID, v.ID)
				if discretePowerGood(name) {
					continue
				}
				add(SensorSample{
					Name:            name,
					Reading:         v.ReadingVolts,
					HasReading:      true,
					Units:           "V",
					PhysicalContext: v.PhysicalContext,
					Kind:            "voltage",
				})
			}
		}
	}
	return out, nil
}

func sensorReporting(s *rfSensor) bool {
	if s == nil {
		return false
	}
	return strings.TrimSpace(s.Status.State) != ""
}

func sensorUnavailableNote(s *rfSensor, hostOff bool) string {
	st := ""
	if s != nil {
		st = strings.TrimSpace(s.Status.State)
	}
	if st != "" && !strings.EqualFold(st, "enabled") {
		return "BMC sensor state: " + st
	}
	if hostOff {
		return "No reading while host is off"
	}
	return "BMC did not return a reading"
}

func uniqueSensorName(seen map[string]struct{}, name, id string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return strings.TrimSpace(id)
	}
	if _, ok := seen[strings.ToLower(name)]; !ok {
		return name
	}
	id = strings.TrimSpace(id)
	if id == "" || strings.EqualFold(id, name) {
		return name
	}
	return name + " (" + id + ")"
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func discretePowerGood(name string) bool {
	n := strings.ToLower(name)
	return strings.Contains(n, " pg") || strings.HasSuffix(n, "pg") ||
		strings.Contains(n, "vshort") || strings.Contains(n, "pfault")
}
