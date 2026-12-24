// SPDX-License-Identifier: AGPL-3.0-or-later

package ai

import (
	"strings"

	"github.com/mattcburns/shoal/prompts"
)

func BuildReconcileAssetPrompt(template, schema, fewshot, rawJSON, partialJSON string) string {
	s := template
	s = strings.ReplaceAll(s, "{{SCHEMA}}", schema)
	s = strings.ReplaceAll(s, "{{FEWSHOT}}", fewshot)
	s = strings.ReplaceAll(s, "{{RAW}}", rawJSON)
	s = strings.ReplaceAll(s, "{{PARTIAL}}", partialJSON)
	return s
}

func BuildFailureScreenOCRPrompt(template, schema, fewshot string) string {
	s := template
	s = strings.ReplaceAll(s, "{{SCHEMA}}", schema)
	s = strings.ReplaceAll(s, "{{FEWSHOT}}", fewshot)
	return s
}

func LoadPromptAssets() (prompts.Assets, error) {
	return prompts.Load()
}
