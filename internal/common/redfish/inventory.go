// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish

import (
	"context"
	"maps"
	"strings"

	"github.com/mattcburns/shoal/internal/common/redact"
)

type InventoryClient interface {
	CollectInventory(ctx context.Context, systemID string) (map[string]map[string]any, error)
}

func (c *client) CollectInventory(ctx context.Context, systemID string) (map[string]map[string]any, error) {
	api, err := c.apiClient()
	if err != nil {
		return nil, err
	}
	out := make(map[string]map[string]any, 4)

	sysURI := ""
	if sys, serr := c.GetSystem(ctx, systemID); serr == nil {
		sysURI = sys.ODataID
	}
	if sysURI != "" {
		var sysRaw map[string]any
		if api.getJSON(ctx, sysURI, &sysRaw) == nil {
			if biosURI := nestedODataID(sysRaw, "Bios"); biosURI != "" {
				var biosRaw map[string]any
				if api.getJSON(ctx, biosURI, &biosRaw) == nil {
					out["bios"] = sanitizeAnyMap(map[string]any{
						"odata_id":           biosURI,
						"id":                 strField(biosRaw, "Id"),
						"name":               strField(biosRaw, "Name"),
						"attribute_registry": strField(biosRaw, "AttributeRegistry"),
						"attributes":         biosRaw["Attributes"],
					})
				}
			}
			if storageURI := nestedODataID(sysRaw, "Storage"); storageURI != "" {
				if controllers := collectStorageControllers(ctx, api, storageURI); len(controllers) > 0 {
					out["storage"] = map[string]any{
						"odata_id":    storageURI,
						"controllers": controllers,
					}
				}
			}
			if ethURI := nestedODataID(sysRaw, "EthernetInterfaces"); ethURI != "" {
				if ifaces := collectEthernetInterfaces(ctx, api, ethURI, 32); len(ifaces) > 0 {
					out["network"] = map[string]any{
						"odata_id":   ethURI,
						"interfaces": ifaces,
					}
				}
			}
		}
	}

	if mgrLinks, err := fetchCollectionLinks(ctx, api, c.root.Managers.ODataID); err == nil && len(mgrLinks) > 0 {
		var mgrRaw map[string]any
		if api.getJSON(ctx, mgrLinks[0], &mgrRaw) == nil {
			bmc := map[string]any{
				"odata_id":         mgrLinks[0],
				"id":               strField(mgrRaw, "Id"),
				"name":             strField(mgrRaw, "Name"),
				"model":            strField(mgrRaw, "Model"),
				"manager_type":     strField(mgrRaw, "ManagerType"),
				"firmware_version": strField(mgrRaw, "FirmwareVersion"),
				"date_time":        strField(mgrRaw, "DateTime"),
				"status":           mgrRaw["Status"],
			}
			if npURI := nestedODataID(mgrRaw, "NetworkProtocol"); npURI != "" {
				var npRaw map[string]any
				if api.getJSON(ctx, npURI, &npRaw) == nil {
					bmc["network_protocol"] = sanitizeAnyMap(npRaw)
				}
			}
			if ethURI := nestedODataID(mgrRaw, "EthernetInterfaces"); ethURI != "" {
				if ifaces := collectEthernetInterfaces(ctx, api, ethURI, 16); len(ifaces) > 0 {
					bmc["ethernet_interfaces"] = ifaces
				}
			}
			out["bmc"] = sanitizeAnyMap(bmc)
		}
	}

	return out, nil
}

func collectStorageControllers(ctx context.Context, api *rfAPI, storageURI string) []map[string]any {
	links, err := fetchCollectionLinks(ctx, api, storageURI)
	if err != nil {
		return nil
	}
	var out []map[string]any
	for idx, uri := range links {
		if idx >= 16 {
			break
		}
		var raw map[string]any
		if api.getJSON(ctx, uri, &raw) != nil {
			continue
		}
		ctrl := map[string]any{
			"odata_id": uri,
			"id":       strField(raw, "Id"),
			"name":     strField(raw, "Name"),
			"status":   raw["Status"],
		}
		if drivesRaw, ok := raw["Drives"].([]any); ok {
			var drives []map[string]any
			for didx, el := range drivesRaw {
				if didx >= 64 {
					break
				}
				dm, _ := el.(map[string]any)
				duri, _ := dm["@odata.id"].(string)
				if duri == "" {
					continue
				}
				var draw map[string]any
				if api.getJSON(ctx, duri, &draw) != nil {
					continue
				}
				drives = append(drives, sanitizeAnyMap(map[string]any{
					"odata_id":       duri,
					"id":             strField(draw, "Id"),
					"name":           strField(draw, "Name"),
					"model":          strField(draw, "Model"),
					"serial_number":  strField(draw, "SerialNumber"),
					"capacity_bytes": draw["CapacityBytes"],
					"media_type":     strField(draw, "MediaType"),
					"protocol":       strField(draw, "Protocol"),
					"status":         draw["Status"],
				}))
			}
			ctrl["drives"] = drives
		}
		if volURI := nestedODataID(raw, "Volumes"); volURI != "" {
			if vlinks, verr := fetchCollectionLinks(ctx, api, volURI); verr == nil {
				var vols []map[string]any
				for vidx, vuri := range vlinks {
					if vidx >= 64 {
						break
					}
					var vraw map[string]any
					if api.getJSON(ctx, vuri, &vraw) != nil {
						continue
					}
					vols = append(vols, sanitizeAnyMap(map[string]any{
						"odata_id":       vuri,
						"id":             strField(vraw, "Id"),
						"name":           strField(vraw, "Name"),
						"capacity_bytes": vraw["CapacityBytes"],
						"raid_type":      strField(vraw, "RAIDType"),
						"status":         vraw["Status"],
					}))
				}
				ctrl["volumes"] = vols
			}
		}
		out = append(out, ctrl)
	}
	return out
}

func collectEthernetInterfaces(ctx context.Context, api *rfAPI, ethURI string, maxCount int) []map[string]any {
	links, err := fetchCollectionLinks(ctx, api, ethURI)
	if err != nil {
		return nil
	}
	var out []map[string]any
	for idx, uri := range links {
		if idx >= maxCount {
			break
		}
		var raw map[string]any
		if api.getJSON(ctx, uri, &raw) != nil {
			continue
		}
		out = append(out, sanitizeAnyMap(map[string]any{
			"odata_id":          uri,
			"id":                strField(raw, "Id"),
			"name":              strField(raw, "Name"),
			"mac_address":       strings.ToLower(strings.TrimSpace(strField(raw, "MACAddress"))),
			"speed_mbps":        raw["SpeedMbps"],
			"link_status":       strField(raw, "LinkStatus"),
			"interface_enabled": raw["InterfaceEnabled"],
			"status":            raw["Status"],
			"ipv4_addresses":    raw["IPv4Addresses"],
			"vlan":              raw["VLAN"],
		}))
	}
	return out
}

func sanitizeAnyMap(m map[string]any) map[string]any {
	return redact.Map(m)
}

func (f *Fake) CollectInventory(_ context.Context, _ string) (map[string]map[string]any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.Inventory) > 0 {
		out := make(map[string]map[string]any, len(f.Inventory))
		for k, v := range f.Inventory {
			cp := make(map[string]any, len(v))
			maps.Copy(cp, v)
			out[k] = cp
		}
		return out, nil
	}
	return map[string]map[string]any{
		"bios": {
			"odata_id":   "/redfish/v1/Systems/1/Bios",
			"id":         "Bios",
			"attributes": map[string]any{"BootMode": "Uefi"},
		},
		"storage": {
			"odata_id":    "/redfish/v1/Systems/1/Storage",
			"controllers": []map[string]any{},
		},
		"network": {
			"odata_id":   "/redfish/v1/Systems/1/EthernetInterfaces",
			"interfaces": []map[string]any{},
		},
		"bmc": {
			"odata_id":         "/redfish/v1/Managers/1",
			"id":               "1",
			"firmware_version": "1.0.0",
		},
	}, nil
}

var (
	_ InventoryClient = (*client)(nil)
	_ InventoryClient = (*Fake)(nil)
)
