// SPDX-License-Identifier: AGPL-3.0-or-later

package ai

import (
	"context"
)

type LLM interface {
	Complete(ctx context.Context, req CompletionRequest) (CompletionResponse, error)
	CompleteVision(ctx context.Context, req VisionRequest) (CompletionResponse, error)
}

type CompletionRequest struct {
	Model       string
	System      string
	User        string
	SchemaName  string
	Temperature float64
	MaxTokens   int
}

type VisionRequest struct {
	CompletionRequest
	Image     []byte
	MediaType string
}

type CompletionResponse struct {
	Content      string
	Model        string
	PromptTokens int
	OutputTokens int
	LatencyMS    int64
}
