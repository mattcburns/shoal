// SPDX-License-Identifier: AGPL-3.0-or-later

package prompts

import "embed"

//go:embed schemas/vendor_profile.v1.json
//go:embed schemas/trust_bundle.v1.json
var fs embed.FS

func VendorProfileSchema() string {
	b, _ := fs.ReadFile("schemas/vendor_profile.v1.json")
	return string(b)
}

func TrustBundleSchema() string {
	b, _ := fs.ReadFile("schemas/trust_bundle.v1.json")
	return string(b)
}
