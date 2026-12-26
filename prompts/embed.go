// SPDX-License-Identifier: AGPL-3.0-or-later

package prompts

import "embed"

//go:embed schemas/script.v1.json
//go:embed schemas/bundle_manifest.v1.json
//go:embed schemas/vendor_profile.v1.json
//go:embed schemas/trust_bundle.v1.json
var fs embed.FS

func ScriptSchema() string {
	b, _ := fs.ReadFile("schemas/script.v1.json")
	return string(b)
}

func BundleManifestSchema() string {
	b, _ := fs.ReadFile("schemas/bundle_manifest.v1.json")
	return string(b)
}

func VendorProfileSchema() string {
	b, _ := fs.ReadFile("schemas/vendor_profile.v1.json")
	return string(b)
}

func TrustBundleSchema() string {
	b, _ := fs.ReadFile("schemas/trust_bundle.v1.json")
	return string(b)
}
