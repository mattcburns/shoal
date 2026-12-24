// SPDX-License-Identifier: AGPL-3.0-or-later

package ai

import (
	"context"
	"fmt"
	"sync"
	"time"
)

type Fake struct {
	mu         sync.Mutex
	Calls      []CompletionRequest
	VisCalls   []VisionRequest
	Content    string
	ResponseFn func(req CompletionRequest) (CompletionResponse, error)
	VisionFn   func(req VisionRequest) (CompletionResponse, error)
	Err        error
}

func (f *Fake) Complete(_ context.Context, req CompletionRequest) (CompletionResponse, error) {
	f.mu.Lock()
	f.Calls = append(f.Calls, req)
	f.mu.Unlock()

	if f.ResponseFn != nil {
		return f.ResponseFn(req)
	}
	if f.Err != nil {
		return CompletionResponse{}, f.Err
	}
	content := f.Content
	if content == "" {
		content = `{"ok":true}`
	}
	return CompletionResponse{
		Content:   content,
		Model:     req.Model,
		LatencyMS: 1,
	}, nil
}

func (f *Fake) CompleteVision(_ context.Context, req VisionRequest) (CompletionResponse, error) {
	f.mu.Lock()
	f.VisCalls = append(f.VisCalls, req)
	f.mu.Unlock()

	if f.VisionFn != nil {
		return f.VisionFn(req)
	}
	if f.Err != nil {
		return CompletionResponse{}, f.Err
	}
	if len(req.Image) == 0 {
		return CompletionResponse{}, fmt.Errorf("ai/fake: empty image")
	}
	content := f.Content
	if content == "" {
		content = `{"ok":true,"vision":true}`
	}
	return CompletionResponse{
		Content:   content,
		Model:     req.Model,
		LatencyMS: 1,
	}, nil
}

func (f *Fake) Reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls = nil
	f.VisCalls = nil
}

var _ LLM = (*Fake)(nil)

type SleepingFake struct {
	Fake
	Delay time.Duration
}

func (s *SleepingFake) Complete(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
	if s.Delay > 0 {
		select {
		case <-ctx.Done():
			return CompletionResponse{}, ctx.Err()
		case <-time.After(s.Delay):
		}
	}
	return s.Fake.Complete(ctx, req)
}
