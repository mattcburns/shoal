// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish

import "encoding/json"

type rfLink struct {
	ODataID string `json:"@odata.id"`
}

type rfCollection struct {
	ODataID  string   `json:"@odata.id"`
	Name     string   `json:"Name"`
	Count    int      `json:"Members@odata.count"`
	Members  []rfLink `json:"Members"`
	NextLink string   `json:"Members@odata.nextLink"`
}

type rfServiceRoot struct {
	ODataID        string `json:"@odata.id"`
	ID             string `json:"Id"`
	Name           string `json:"Name"`
	RedfishVersion string `json:"RedfishVersion"`
	UUID           string `json:"UUID"`
	Systems        rfLink `json:"Systems"`
	Managers       rfLink `json:"Managers"`
	Chassis        rfLink `json:"Chassis"`
	UpdateService  rfLink `json:"UpdateService"`
	Links          struct {
		Sessions rfLink `json:"Sessions"`
	} `json:"Links"`
}

type rfStatus struct {
	Health       string `json:"Health"`
	HealthRollup string `json:"HealthRollup"`
	State        string `json:"State"`
}

type rfBootFields struct {
	BootSourceOverrideEnabled string `json:"BootSourceOverrideEnabled"`
	BootSourceOverrideTarget  string `json:"BootSourceOverrideTarget"`
}

type rfSerialConsoleProtocol struct {
	ConsoleEntryCommand string `json:"ConsoleEntryCommand"`
	Port                int    `json:"Port"`
	ServiceEnabled      bool   `json:"ServiceEnabled"`
}

type rfHostSerialConsole struct {
	IPMI   rfSerialConsoleProtocol `json:"IPMI"`
	SSH    rfSerialConsoleProtocol `json:"SSH"`
	Telnet rfSerialConsoleProtocol `json:"Telnet"`
}

type rfComputerSystem struct {
	ODataID       string              `json:"@odata.id"`
	ID            string              `json:"Id"`
	Name          string              `json:"Name"`
	UUID          string              `json:"UUID"`
	SerialNumber  string              `json:"SerialNumber"`
	Manufacturer  string              `json:"Manufacturer"`
	Model         string              `json:"Model"`
	PowerState    string              `json:"PowerState"`
	Boot          json.RawMessage     `json:"Boot"`
	SerialConsole rfHostSerialConsole `json:"SerialConsole"`
	LogServices   rfLink              `json:"LogServices"`
	VirtualMedia  rfLink              `json:"VirtualMedia"`
	Oem           map[string]any      `json:"Oem"`
	Actions       struct {
		Reset struct {
			Target            string   `json:"target"`
			AllowedResetTypes []string `json:"ResetType@Redfish.AllowableValues"`
		} `json:"#ComputerSystem.Reset"`
	} `json:"Actions"`
}

func (s *rfComputerSystem) bootFields() rfBootFields {
	var f rfBootFields
	if len(s.Boot) > 0 {
		_ = json.Unmarshal(s.Boot, &f)
	}
	return f
}

type rfManagerSerialConsole struct {
	ConnectTypesSupported []string `json:"ConnectTypesSupported"`
	ServiceEnabled        bool     `json:"ServiceEnabled"`
}

const rfSerialConnectTypeSSH = "SSH"

type rfManager struct {
	ODataID         string                 `json:"@odata.id"`
	ID              string                 `json:"Id"`
	Name            string                 `json:"Name"`
	Model           string                 `json:"Model"`
	UUID            string                 `json:"UUID"`
	SerialConsole   rfManagerSerialConsole `json:"SerialConsole"`
	LogServices     rfLink                 `json:"LogServices"`
	VirtualMedia    rfLink                 `json:"VirtualMedia"`
	NetworkProtocol rfLink                 `json:"NetworkProtocol"`
	Oem             map[string]any         `json:"Oem"`
}

type rfProtocolSetting struct {
	Port            int  `json:"Port"`
	ProtocolEnabled bool `json:"ProtocolEnabled"`
}

type rfNetworkProtocolSettings struct {
	SSH rfProtocolSetting `json:"SSH"`
}

type rfVirtualMedia struct {
	ODataID    string   `json:"@odata.id"`
	ID         string   `json:"Id"`
	Name       string   `json:"Name"`
	Image      string   `json:"Image"`
	Inserted   bool     `json:"Inserted"`
	MediaTypes []string `json:"MediaTypes"`
	Actions    struct {
		EjectMedia struct {
			Target string `json:"target"`
		} `json:"#VirtualMedia.EjectMedia"`
		InsertMedia struct {
			Target string `json:"target"`
		} `json:"#VirtualMedia.InsertMedia"`
	} `json:"Actions"`
}

const rfSELLogEntryType = "SEL"

type rfLogService struct {
	ODataID      string `json:"@odata.id"`
	ID           string `json:"Id"`
	Name         string `json:"Name"`
	LogEntryType string `json:"LogEntryType"`
	Entries      rfLink `json:"Entries"`
}

type rfLogEntry struct {
	ODataID        string `json:"@odata.id"`
	ID             string `json:"Id"`
	Name           string `json:"Name"`
	Message        string `json:"Message"`
	Description    string `json:"Description"`
	MessageID      string `json:"MessageId"`
	Severity       string `json:"Severity"`
	EntryType      string `json:"EntryType"`
	Created        string `json:"Created"`
	EventTimestamp string `json:"EventTimestamp"`
	SensorType     string `json:"SensorType"`
	SensorNumber   int    `json:"SensorNumber"`
}

type rfChassis struct {
	ODataID     string `json:"@odata.id"`
	ID          string `json:"Id"`
	Name        string `json:"Name"`
	LogServices rfLink `json:"LogServices"`
	Sensors     rfLink `json:"Sensors"`
	Thermal     rfLink `json:"Thermal"`
	Power       rfLink `json:"Power"`
}

type rfSensor struct {
	ODataID         string   `json:"@odata.id"`
	ID              string   `json:"Id"`
	Name            string   `json:"Name"`
	ReadingType     string   `json:"ReadingType"`
	Reading         float64  `json:"Reading"`
	ReadingUnits    string   `json:"ReadingUnits"`
	PhysicalContext string   `json:"PhysicalContext"`
	Status          rfStatus `json:"Status"`
}

type rfThermal struct {
	ODataID      string          `json:"@odata.id"`
	Temperatures []rfTemperature `json:"Temperatures"`
	Fans         []rfFan         `json:"Fans"`
}

type rfTemperature struct {
	ODataID         string  `json:"@odata.id"`
	MemberID        string  `json:"MemberId"`
	ID              string  `json:"Id"`
	Name            string  `json:"Name"`
	ReadingCelsius  float64 `json:"ReadingCelsius"`
	PhysicalContext string  `json:"PhysicalContext"`
}

type rfFan struct {
	ODataID         string  `json:"@odata.id"`
	MemberID        string  `json:"MemberId"`
	ID              string  `json:"Id"`
	Name            string  `json:"Name"`
	Reading         float64 `json:"Reading"`
	ReadingUnits    string  `json:"ReadingUnits"`
	PhysicalContext string  `json:"PhysicalContext"`
}

type rfPower struct {
	ODataID  string      `json:"@odata.id"`
	Voltages []rfVoltage `json:"Voltages"`
}

type rfVoltage struct {
	ODataID         string  `json:"@odata.id"`
	MemberID        string  `json:"MemberId"`
	ID              string  `json:"Id"`
	Name            string  `json:"Name"`
	ReadingVolts    float64 `json:"ReadingVolts"`
	PhysicalContext string  `json:"PhysicalContext"`
}

type rfUpdateService struct {
	ODataID           string `json:"@odata.id"`
	FirmwareInventory rfLink `json:"FirmwareInventory"`
	SoftwareInventory rfLink `json:"SoftwareInventory"`
}

type rfSoftwareInventory struct {
	ODataID      string   `json:"@odata.id"`
	ID           string   `json:"Id"`
	Name         string   `json:"Name"`
	Version      string   `json:"Version"`
	SoftwareID   string   `json:"SoftwareId"`
	Manufacturer string   `json:"Manufacturer"`
	ReleaseDate  string   `json:"ReleaseDate"`
	Status       rfStatus `json:"Status"`
	Updateable   bool     `json:"Updateable"`
}
