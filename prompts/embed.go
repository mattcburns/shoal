// SPDX-License-Identifier: AGPL-3.0-or-later

// Package prompts embeds versioned JSON schemas and the built-in AI agent operator guide.
package prompts

import "embed"

//go:embed schemas/script.v1.json
//go:embed schemas/bundle_manifest.v1.json
//go:embed agent_guide.md
var fs embed.FS

// AgentGuide returns the embedded Markdown system prompt / operator guide for AI agents.
func AgentGuide() string {
	b, _ := fs.ReadFile("agent_guide.md")
	return string(b)
}

// ScriptSchema returns the embedded Draft 2020-12 JSON Schema for script.v1.json.
func ScriptSchema() string {
	b, _ := fs.ReadFile("schemas/script.v1.json")
	return string(b)
}

// BundleManifestSchema returns the embedded Draft 2020-12 JSON Schema for bundle_manifest.v1.json.
func BundleManifestSchema() string {
	b, _ := fs.ReadFile("schemas/bundle_manifest.v1.json")
	return string(b)
}
