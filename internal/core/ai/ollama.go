// SPDX-License-Identifier: AGPL-3.0-or-later

package ai

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type Ollama struct {
	BaseURL     string
	TextModel   string
	VisionModel string
	HTTP        *http.Client
}

func NewOllama(baseURL, textModel, visionModel string) *Ollama {
	return &Ollama{
		BaseURL:     strings.TrimRight(baseURL, "/"),
		TextModel:   textModel,
		VisionModel: visionModel,
		HTTP:        &http.Client{Timeout: 5 * time.Minute},
	}
}

type ollamaChatRequest struct {
	Model    string              `json:"model"`
	Messages []ollamaChatMessage `json:"messages"`
	Stream   bool                `json:"stream"`
	Format   string              `json:"format,omitempty"`
}

type ollamaChatMessage struct {
	Role    string   `json:"role"`
	Content string   `json:"content"`
	Images  []string `json:"images,omitempty"`
}

type ollamaChatResponse struct {
	Message struct {
		Content string `json:"content"`
	} `json:"message"`
	Model           string `json:"model"`
	PromptEvalCount int    `json:"prompt_eval_count"`
	EvalCount       int    `json:"eval_count"`
}

func (o *Ollama) Complete(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
	model := req.Model
	if model == "" {
		model = o.TextModel
	}
	if model == "" {
		return CompletionResponse{}, fmt.Errorf("ai/ollama: no text model configured")
	}
	return o.chat(ctx, model, req.System, req.User, nil, true)
}

func (o *Ollama) CompleteVision(ctx context.Context, req VisionRequest) (CompletionResponse, error) {
	if len(req.Image) == 0 {
		return CompletionResponse{}, fmt.Errorf("ai/ollama: empty image")
	}
	model := req.Model
	if model == "" {
		model = o.VisionModel
	}
	if model == "" {
		model = o.TextModel
	}
	if model == "" {
		return CompletionResponse{}, fmt.Errorf("ai/ollama: no vision model configured (set SHOAL_AI_VISION_MODEL)")
	}
	if o.VisionModel == "" && model == o.TextModel {
		return CompletionResponse{}, fmt.Errorf("ai/ollama: photo path requires SHOAL_AI_VISION_MODEL (text model %q cannot accept images)", model)
	}
	b64 := base64.StdEncoding.EncodeToString(req.Image)
	resp, err := o.generate(ctx, model, req.User, []string{b64})
	if err == nil && strings.TrimSpace(resp.Content) != "" {
		return resp, nil
	}
	chatResp, chatErr := o.chat(ctx, model, "", req.User, []string{b64}, false)
	if chatErr != nil {
		if err != nil {
			return CompletionResponse{}, fmt.Errorf("ai/ollama: vision generate: %w; chat: %w", err, chatErr)
		}
		return CompletionResponse{}, chatErr
	}
	if strings.TrimSpace(chatResp.Content) == "" && err != nil {
		return CompletionResponse{}, fmt.Errorf("ai/ollama: vision empty (generate: %w)", err)
	}
	return chatResp, nil
}

func (o *Ollama) generate(ctx context.Context, model, prompt string, images []string) (CompletionResponse, error) {
	if o.BaseURL == "" {
		return CompletionResponse{}, fmt.Errorf("ai/ollama: empty base URL")
	}
	payload := map[string]any{
		"model":  model,
		"prompt": prompt,
		"stream": false,
	}
	if len(images) > 0 {
		payload["images"] = images
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return CompletionResponse{}, err
	}
	start := time.Now()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, o.BaseURL+"/api/generate", bytes.NewReader(body))
	if err != nil {
		return CompletionResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	client := o.HTTP
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Minute}
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return CompletionResponse{}, fmt.Errorf("ai/ollama: generate: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return CompletionResponse{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return CompletionResponse{}, fmt.Errorf("ai/ollama: generate status %d: %s", resp.StatusCode, truncate(string(raw), 200))
	}
	var parsed struct {
		Response        string `json:"response"`
		Model           string `json:"model"`
		PromptEvalCount int    `json:"prompt_eval_count"`
		EvalCount       int    `json:"eval_count"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return CompletionResponse{}, fmt.Errorf("ai/ollama: generate decode: %w", err)
	}
	return CompletionResponse{
		Content:      parsed.Response,
		Model:        firstNonEmpty(parsed.Model, model),
		PromptTokens: parsed.PromptEvalCount,
		OutputTokens: parsed.EvalCount,
		LatencyMS:    time.Since(start).Milliseconds(),
	}, nil
}

func (o *Ollama) chat(ctx context.Context, model, system, user string, images []string, wantJSON bool) (CompletionResponse, error) {
	if o.BaseURL == "" {
		return CompletionResponse{}, fmt.Errorf("ai/ollama: empty base URL")
	}
	msgs := make([]ollamaChatMessage, 0, 2)
	if system != "" {
		msgs = append(msgs, ollamaChatMessage{Role: "system", Content: system})
	}
	um := ollamaChatMessage{Role: "user", Content: user}
	if len(images) > 0 {
		um.Images = images
	}
	msgs = append(msgs, um)

	reqBody := ollamaChatRequest{
		Model:    model,
		Messages: msgs,
		Stream:   false,
	}
	if wantJSON {
		reqBody.Format = "json"
	}
	body, err := json.Marshal(reqBody)
	if err != nil {
		return CompletionResponse{}, err
	}

	start := time.Now()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, o.BaseURL+"/api/chat", bytes.NewReader(body))
	if err != nil {
		return CompletionResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")

	client := o.HTTP
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Minute}
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return CompletionResponse{}, fmt.Errorf("ai/ollama: chat: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return CompletionResponse{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return CompletionResponse{}, fmt.Errorf("ai/ollama: status %d: %s", resp.StatusCode, truncate(string(raw), 200))
	}
	var parsed ollamaChatResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return CompletionResponse{}, fmt.Errorf("ai/ollama: decode response: %w", err)
	}
	return CompletionResponse{
		Content:      parsed.Message.Content,
		Model:        firstNonEmpty(parsed.Model, model),
		PromptTokens: parsed.PromptEvalCount,
		OutputTokens: parsed.EvalCount,
		LatencyMS:    time.Since(start).Milliseconds(),
	}, nil
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

var _ LLM = (*Ollama)(nil)
