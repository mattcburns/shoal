// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"fmt"
	"strings"

	"github.com/mattcburns/shoal/internal/common/secrets"
)

var devicePowerResetTypes = map[string]struct{}{
	"On":               {},
	"ForceOff":         {},
	"ForceRestart":     {},
	"GracefulRestart":  {},
	"GracefulShutdown": {},
}

func validateDeviceCredentials(username, password string) error {
	_ = password
	if strings.TrimSpace(username) == "" {
		return fmt.Errorf("validate: username is required")
	}
	return nil
}

func validateDeviceCredentialsPut(req DeviceCredentialsPut) error {
	if ref := strings.TrimSpace(req.CredentialRef); ref != "" && strings.TrimSpace(req.Username) == "" && req.Password == "" {
		if err := secrets.ValidateRef(ref); err != nil {
			return fmt.Errorf("validate: %w", err)
		}
		return nil
	}
	return validateDeviceCredentials(req.Username, req.Password)
}

func validateDevicePoll(bmcEndpoint string) error {
	if strings.TrimSpace(bmcEndpoint) == "" {
		return fmt.Errorf("validate: bmc_endpoint is required")
	}
	return nil
}

func validateDevicePower(resetType, bmcEndpoint string) error {
	if strings.TrimSpace(bmcEndpoint) == "" {
		return fmt.Errorf("validate: bmc_endpoint is required")
	}
	rt := strings.TrimSpace(resetType)
	if _, ok := devicePowerResetTypes[rt]; !ok {
		return fmt.Errorf("validate: reset_type must be one of On, ForceOff, ForceRestart, GracefulRestart, GracefulShutdown")
	}
	return nil
}

func validateCreateDevice(name, serial string) error {
	if strings.TrimSpace(name) == "" && strings.TrimSpace(serial) == "" {
		return fmt.Errorf("validate: name or serial is required")
	}
	return nil
}

func ValidateDevicePower(resetType, bmcEndpoint string) error {
	return validateDevicePower(resetType, bmcEndpoint)
}
