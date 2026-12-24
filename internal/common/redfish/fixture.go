// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

type SystemFixture struct {
	ID           string `json:"Id"`
	Name         string `json:"Name"`
	SerialNumber string `json:"SerialNumber"`
	Manufacturer string `json:"Manufacturer"`
	Model        string `json:"Model"`
	PowerState   string `json:"PowerState"`
	ODataID      string `json:"@odata.id"`
}

func LoadSystemFixture(path string) (SystemFixture, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return SystemFixture{}, err
	}
	var f SystemFixture
	if err := json.Unmarshal(b, &f); err != nil {
		return SystemFixture{}, fmt.Errorf("redfish fixture %s: %w", path, err)
	}
	if strings.TrimSpace(f.SerialNumber) == "" && strings.TrimSpace(f.ID) == "" {
		return SystemFixture{}, fmt.Errorf("redfish fixture %s: missing SerialNumber and Id", path)
	}
	return f, nil
}

func (f SystemFixture) ToSystemInfo() SystemInfo {
	id := f.ID
	if id == "" {
		id = f.Name
	}
	odata := f.ODataID
	if odata == "" && id != "" {
		odata = "/redfish/v1/Systems/" + id
	}
	return SystemInfo{
		ID:           id,
		Name:         f.Name,
		Serial:       f.SerialNumber,
		Manufacturer: f.Manufacturer,
		Model:        f.Model,
		PowerState:   f.PowerState,
		ODataID:      odata,
	}
}
