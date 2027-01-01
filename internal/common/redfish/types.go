// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish

import (
	"time"

	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
)

type Config struct {
	BaseURL               string
	Username              string
	Password              string
	AuthMode              string
	InsecureSkipVerify    bool
	TLSPQCMode            string
	CAFile                string
	CADir                 string
	SSHHostKeyFingerprint string
	SSHStrictHostKey      bool
	SSHRequirePQKEX       bool
	VRF                   string
	MaxConcurrent         int
	RequestTimeout        time.Duration
	VendorProfiles        *profiles.Registry
}

type ServiceRoot struct {
	Name           string
	RedfishVersion string
	UUID           string
	SystemsURL     string
	ManagersURL    string
}

type SystemInfo struct {
	ID           string
	Name         string
	UUID         string
	Serial       string
	Model        string
	Manufacturer string
	PowerState   string
	ODataID      string
}

type BootInfo struct {
	OverrideEnabled string
	OverrideTarget  string
}

type VirtualMedia struct {
	URI        string
	Name       string
	ID         string
	Image      string
	Inserted   bool
	MediaTypes []string
	SupportsCD bool
}

type SELOptions struct {
	MaxEntries int
	Since      time.Time
}

type SELEntry struct {
	ID         string
	Message    string
	Severity   string
	EntryType  string
	Created    time.Time
	SensorType string
	SensorNum  int
	ODataID    string
	LogService string
}

type FirmwareComponent struct {
	ID           string
	Name         string
	Version      string
	SoftwareID   string
	Manufacturer string
	ReleaseDate  string
	Health       string
	State        string
	Updateable   bool
}

type SensorSample struct {
	Name            string
	Reading         float64
	HasReading      bool
	Note            string
	Units           string
	PhysicalContext string
	Status          string
	Kind            string
}
