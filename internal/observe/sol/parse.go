// SPDX-License-Identifier: AGPL-3.0-or-later

package sol

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/common/models"
)

const SchemaVersion = 1

func ParseLine(line string) (models.SOLMarker, bool) {
	line = strings.TrimSpace(line)
	if idx := strings.Index(line, "SHOAL|"); idx >= 0 {
		line = line[idx:]
	}
	if !strings.HasPrefix(line, "SHOAL|") {
		return models.SOLMarker{}, false
	}
	parts := strings.SplitN(line, "|", 7)
	if len(parts) < 7 {
		return models.SOLMarker{}, false
	}
	ver, err := strconv.Atoi(parts[1])
	if err != nil || ver != SchemaVersion {
		return models.SOLMarker{}, false
	}
	seq, err := strconv.Atoi(parts[2])
	if err != nil {
		return models.SOLMarker{}, false
	}
	ts, err := time.Parse(time.RFC3339, parts[3])
	if err != nil {
		ts, err = time.Parse("2006-01-02T15:04:05Z", parts[3])
		if err != nil {
			return models.SOLMarker{}, false
		}
	}
	phase := parts[4]
	var percent *int
	if parts[5] != "" && parts[5] != "-" {
		p, err := strconv.Atoi(parts[5])
		if err != nil {
			return models.SOLMarker{}, false
		}
		percent = &p
	}
	state, detail, _ := strings.Cut(parts[6], "|")

	switch state {
	case "OK", "WARN", "ERROR", "HEARTBEAT":
	default:
		return models.SOLMarker{}, false
	}

	return models.SOLMarker{
		SchemaVer: ver,
		Seq:       seq,
		Timestamp: ts.UTC(),
		Phase:     phase,
		Percent:   percent,
		State:     state,
		Detail:    detail,
	}, true
}

func IsTerminal(m models.SOLMarker) bool {
	if m.State == "ERROR" {
		return true
	}
	if strings.EqualFold(m.Phase, "ERROR") {
		return true
	}
	if strings.EqualFold(m.Phase, "DONE") && m.State == "OK" {
		return true
	}
	return false
}

func IsStageComplete(m models.SOLMarker) bool {
	if IsTerminal(m) {
		return true
	}
	if strings.EqualFold(m.Phase, "PREP_DONE") && (m.State == "OK" || m.State == "" || m.State == "HEARTBEAT") {
		return m.State == "OK" || m.State == ""
	}
	return false
}

func TerminalReasonFromMarker(m models.SOLMarker) string {
	if strings.EqualFold(m.Phase, "DONE") && m.State == "OK" {
		return "done_ok"
	}
	return "marker_error"
}

func FormatMarkerLine(m models.SOLMarker) string {
	ts := m.Timestamp.UTC()
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	pct := "-"
	if m.Percent != nil {
		pct = strconv.Itoa(*m.Percent)
	}
	ver := m.SchemaVer
	if ver == 0 {
		ver = SchemaVersion
	}
	return fmt.Sprintf("SHOAL|%d|%d|%s|%s|%s|%s|%s",
		ver, m.Seq, ts.Format(time.RFC3339), m.Phase, pct, m.State, m.Detail)
}
