// SPDX-License-Identifier: AGPL-3.0-or-later

// Package prompts embeds versioned prompt and schema assets for Core AI.
package prompts

import (
	"embed"
	"fmt"
)

//go:embed schemas/normalization_result.v1.json
//go:embed schemas/failure_screen_ocr.v1.json
//go:embed schemas/script.v1.json
//go:embed schemas/bundle_manifest.v1.json
//go:embed reconcile_asset.v1.md
//go:embed failure_screen_ocr.v1.md
//go:embed fewshot/reconcile_asset.v1.jsonl
//go:embed fewshot/failure_screen_ocr.v1.jsonl
var fs embed.FS

// Assets is the set of files used by reconcile and failure-screen OCR.
type Assets struct {
	SchemaNormalizationResult string
	SchemaFailureScreenOCR    string
	ReconcileAssetMD          string
	ReconcileAssetFewShot     string
	FailureScreenOCRMD        string
	FailureScreenOCRFewShot   string
}

// Load reads embedded prompt files.
func Load() (Assets, error) {
	schema, err := fs.ReadFile("schemas/normalization_result.v1.json")
	if err != nil {
		return Assets{}, fmt.Errorf("prompts: schema normalization: %w", err)
	}
	md, err := fs.ReadFile("reconcile_asset.v1.md")
	if err != nil {
		return Assets{}, fmt.Errorf("prompts: reconcile_asset: %w", err)
	}
	few, err := fs.ReadFile("fewshot/reconcile_asset.v1.jsonl")
	if err != nil {
		return Assets{}, fmt.Errorf("prompts: fewshot asset: %w", err)
	}
	ocrSchema, err := fs.ReadFile("schemas/failure_screen_ocr.v1.json")
	if err != nil {
		return Assets{}, fmt.Errorf("prompts: schema failure_screen_ocr: %w", err)
	}
	ocrMD, err := fs.ReadFile("failure_screen_ocr.v1.md")
	if err != nil {
		return Assets{}, fmt.Errorf("prompts: failure_screen_ocr: %w", err)
	}
	ocrFew, err := fs.ReadFile("fewshot/failure_screen_ocr.v1.jsonl")
	if err != nil {
		return Assets{}, fmt.Errorf("prompts: fewshot failure_screen_ocr: %w", err)
	}
	return Assets{
		SchemaNormalizationResult: string(schema),
		SchemaFailureScreenOCR:    string(ocrSchema),
		ReconcileAssetMD:          string(md),
		ReconcileAssetFewShot:     string(few),
		FailureScreenOCRMD:        string(ocrMD),
		FailureScreenOCRFewShot:   string(ocrFew),
	}, nil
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
