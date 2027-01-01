// Copyright 2026 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package gollm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
)

// fakeBedrockRuntime is a fake bedrockRuntimeClient for unit tests.
type fakeBedrockRuntime struct {
	converseCalls       int
	converseStreamCalls int

	converseFn       func(ctx context.Context, params *bedrockruntime.ConverseInput) (*bedrockruntime.ConverseOutput, error)
	converseStreamFn func(ctx context.Context, params *bedrockruntime.ConverseStreamInput) (bedrockEventStream, error)

	lastConverseMessages []types.Message
	lastStreamMessages   []types.Message
}

func (f *fakeBedrockRuntime) Converse(ctx context.Context, params *bedrockruntime.ConverseInput, optFns ...func(*bedrockruntime.Options)) (*bedrockruntime.ConverseOutput, error) {
	f.converseCalls++
	f.lastConverseMessages = params.Messages
	if f.converseFn == nil {
		return nil, errors.New("Converse not configured")
	}
	return f.converseFn(ctx, params)
}

func (f *fakeBedrockRuntime) ConverseStream(ctx context.Context, params *bedrockruntime.ConverseStreamInput, optFns ...func(*bedrockruntime.Options)) (bedrockEventStream, error) {
	f.converseStreamCalls++
	f.lastStreamMessages = params.Messages
	if f.converseStreamFn == nil {
		return nil, errors.New("ConverseStream not configured")
	}
	return f.converseStreamFn(ctx, params)
}

// fakeBedrockStream is a bedrockEventStream backed by a closed channel.
type fakeBedrockStream struct {
	events <-chan types.ConverseStreamOutput
	err    error
}

func newFakeBedrockStream(events []types.ConverseStreamOutput, err error) *fakeBedrockStream {
	ch := make(chan types.ConverseStreamOutput, len(events))
	for _, event := range events {
		ch <- event
	}
	close(ch)
	return &fakeBedrockStream{events: ch, err: err}
}

func (s *fakeBedrockStream) Events() <-chan types.ConverseStreamOutput { return s.events }
func (s *fakeBedrockStream) Close() error                              { return nil }
func (s *fakeBedrockStream) Err() error                                { return s.err }

func newTestBedrockChat(runtime bedrockRuntimeClient) *bedrockChat {
	return &bedrockChat{
		client:   &BedrockClient{client: runtime},
		model:    "test-model",
		messages: []types.Message{},
	}
}

func textDeltaEvent(text string) types.ConverseStreamOutput {
	return &types.ConverseStreamOutputMemberContentBlockDelta{
		Value: types.ContentBlockDeltaEvent{
			ContentBlockIndex: aws.Int32(0),
			Delta:             &types.ContentBlockDeltaMemberText{Value: text},
		},
	}
}

func toolUseStartEvent(index int32, id, name string) types.ConverseStreamOutput {
	return &types.ConverseStreamOutputMemberContentBlockStart{
		Value: types.ContentBlockStartEvent{
			ContentBlockIndex: aws.Int32(index),
			Start: &types.ContentBlockStartMemberToolUse{
				Value: types.ToolUseBlockStart{
					ToolUseId: aws.String(id),
					Name:      aws.String(name),
				},
			},
		},
	}
}

func toolUseDeltaEvent(index int32, inputJSON string) types.ConverseStreamOutput {
	return &types.ConverseStreamOutputMemberContentBlockDelta{
		Value: types.ContentBlockDeltaEvent{
			ContentBlockIndex: aws.Int32(index),
			Delta: &types.ContentBlockDeltaMemberToolUse{
				Value: types.ToolUseBlockDelta{Input: aws.String(inputJSON)},
			},
		},
	}
}

func toolUseStopEvent(index int32) types.ConverseStreamOutput {
	return &types.ConverseStreamOutputMemberContentBlockStop{
		Value: types.ContentBlockStopEvent{ContentBlockIndex: aws.Int32(index)},
	}
}

func metadataEvent() types.ConverseStreamOutput {
	return &types.ConverseStreamOutputMemberMetadata{
		Value: types.ConverseStreamMetadataEvent{
			Usage: &types.TokenUsage{
				InputTokens:  aws.Int32(1),
				OutputTokens: aws.Int32(1),
				TotalTokens:  aws.Int32(2),
			},
			Metrics: &types.ConverseStreamMetrics{LatencyMs: aws.Int64(1)},
		},
	}
}

// fakeHTTPStatusError mimics an AWS smithy response error exposing an HTTP
// status code and an API error code.
type fakeHTTPStatusError struct {
	status int
	code   string
}

func (e *fakeHTTPStatusError) Error() string       { return "fake aws error" }
func (e *fakeHTTPStatusError) HTTPStatusCode() int { return e.status }
func (e *fakeHTTPStatusError) ErrorCode() string   { return e.code }

type fakeTimeoutError struct{}

func (fakeTimeoutError) Error() string   { return "i/o timeout" }
func (fakeTimeoutError) Timeout() bool   { return true }
func (fakeTimeoutError) Temporary() bool { return true }

func TestBedrockIsRetryableError(t *testing.T) {
	chat := newTestBedrockChat(&fakeBedrockRuntime{})

	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil, want: false},
		{name: "throttling exception", err: &types.ThrottlingException{Message: aws.String("rate exceeded")}, want: true},
		{name: "service unavailable exception", err: &types.ServiceUnavailableException{}, want: true},
		{name: "internal server exception", err: &types.InternalServerException{}, want: true},
		{name: "model timeout exception", err: &types.ModelTimeoutException{}, want: true},
		{name: "model not ready exception", err: &types.ModelNotReadyException{}, want: true},
		{name: "validation exception", err: &types.ValidationException{}, want: false},
		{name: "access denied exception", err: &types.AccessDeniedException{}, want: false},
		{name: "wrapped throttling exception", err: fmt.Errorf("bedrock stream error: %w", &types.ThrottlingException{}), want: true},
		{name: "http 429 response", err: &fakeHTTPStatusError{status: http.StatusTooManyRequests}, want: true},
		{name: "http 503 response", err: &fakeHTTPStatusError{status: http.StatusServiceUnavailable}, want: true},
		{name: "http 400 response", err: &fakeHTTPStatusError{status: http.StatusBadRequest}, want: false},
		{name: "http 403 response", err: &fakeHTTPStatusError{status: http.StatusForbidden, code: "AccessDeniedException"}, want: false},
		{name: "network timeout", err: fakeTimeoutError{}, want: true},
		{name: "generic error", err: errors.New("something went wrong"), want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := chat.IsRetryableError(tt.err); got != tt.want {
				t.Errorf("IsRetryableError(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestBedrockSendStreamingOpenErrorDoesNotMutateHistory(t *testing.T) {
	fake := &fakeBedrockRuntime{
		converseStreamFn: func(ctx context.Context, params *bedrockruntime.ConverseStreamInput) (bedrockEventStream, error) {
			return nil, &types.ThrottlingException{Message: aws.String("rate exceeded")}
		},
	}
	chat := newTestBedrockChat(fake)

	if _, err := chat.SendStreaming(context.Background(), "hello"); err == nil {
		t.Fatalf("expected SendStreaming to return the throttling error")
	}
	if len(chat.messages) != 0 {
		t.Fatalf("history must not be mutated when the request fails, got %d messages", len(chat.messages))
	}
}

func TestBedrockSendStreamingRetriesWithoutDuplicatingHistory(t *testing.T) {
	var streamCalls int
	fake := &fakeBedrockRuntime{
		converseStreamFn: func(ctx context.Context, params *bedrockruntime.ConverseStreamInput) (bedrockEventStream, error) {
			if streamCalls == 0 {
				streamCalls++
				return nil, &types.ThrottlingException{Message: aws.String("rate exceeded")}
			}
			streamCalls++
			return newFakeBedrockStream([]types.ConverseStreamOutput{
				textDeltaEvent("hello back"),
				metadataEvent(),
			}, nil), nil
		},
	}
	chat := newTestBedrockChat(fake)
	retrying := NewRetryChat[Chat](chat, RetryConfig{
		MaxAttempts:    3,
		InitialBackoff: time.Millisecond,
		MaxBackoff:     2 * time.Millisecond,
		BackoffFactor:  1,
		Jitter:         false,
	})

	stream, err := retrying.SendStreaming(context.Background(), "hello")
	if err != nil {
		t.Fatalf("SendStreaming returned unexpected error after retry: %v", err)
	}
	for response, err := range stream {
		if err != nil {
			t.Fatalf("unexpected stream error: %v", err)
		}
		_ = response
	}

	if streamCalls != 2 {
		t.Fatalf("ConverseStream called %d times, want 2", streamCalls)
	}
	if len(chat.messages) != 2 {
		t.Fatalf("expected 2 messages (user + assistant), got %d: %+v", len(chat.messages), chat.messages)
	}
	if got := chat.messages[0]; got.Role != types.ConversationRoleUser {
		t.Errorf("messages[0].Role = %q, want user", got.Role)
	}
	userText, ok := chat.messages[0].Content[0].(*types.ContentBlockMemberText)
	if !ok || userText.Value != "hello" {
		t.Errorf("messages[0].Content[0] = %#v, want text %q", chat.messages[0].Content[0], "hello")
	}
	if got := chat.messages[1]; got.Role != types.ConversationRoleAssistant {
		t.Errorf("messages[1].Role = %q, want assistant", got.Role)
	}
	assistantText, ok := chat.messages[1].Content[0].(*types.ContentBlockMemberText)
	if !ok || assistantText.Value != "hello back" {
		t.Errorf("messages[1].Content[0] = %#v, want text %q", chat.messages[1].Content[0], "hello back")
	}
}

func TestBedrockSendStreamingStreamErrorRollsBackHistory(t *testing.T) {
	fake := &fakeBedrockRuntime{
		converseStreamFn: func(ctx context.Context, params *bedrockruntime.ConverseStreamInput) (bedrockEventStream, error) {
			return newFakeBedrockStream([]types.ConverseStreamOutput{
				toolUseStartEvent(0, "tool-1", "kubectl"),
				toolUseDeltaEvent(0, `{"command":"get pods"}`),
				toolUseStopEvent(0),
			}, errors.New("connection reset by peer")), nil
		},
	}
	chat := newTestBedrockChat(fake)

	stream, err := chat.SendStreaming(context.Background(), "list pods")
	if err != nil {
		t.Fatalf("SendStreaming returned unexpected error: %v", err)
	}
	var streamErr error
	for _, err := range stream {
		if err != nil {
			streamErr = err
		}
	}
	if streamErr == nil {
		t.Fatalf("expected the stream error to be surfaced")
	}
	if len(chat.messages) != 0 {
		t.Fatalf("failed stream must not commit tool calls or user message, got %d messages: %+v", len(chat.messages), chat.messages)
	}
}

func TestBedrockSendStreamingCommitsToolCallsOnSuccess(t *testing.T) {
	fake := &fakeBedrockRuntime{
		converseStreamFn: func(ctx context.Context, params *bedrockruntime.ConverseStreamInput) (bedrockEventStream, error) {
			return newFakeBedrockStream([]types.ConverseStreamOutput{
				toolUseStartEvent(0, "tool-1", "kubectl"),
				toolUseDeltaEvent(0, `{"command":"get pods"}`),
				toolUseStopEvent(0),
				metadataEvent(),
			}, nil), nil
		},
	}
	chat := newTestBedrockChat(fake)

	stream, err := chat.SendStreaming(context.Background(), "list pods")
	if err != nil {
		t.Fatalf("SendStreaming returned unexpected error: %v", err)
	}
	for response, err := range stream {
		if err != nil {
			t.Fatalf("unexpected stream error: %v", err)
		}
		_ = response
	}

	if len(chat.messages) != 2 {
		t.Fatalf("expected 2 messages (user + assistant), got %d: %+v", len(chat.messages), chat.messages)
	}
	assistant := chat.messages[1]
	if assistant.Role != types.ConversationRoleAssistant {
		t.Errorf("messages[1].Role = %q, want assistant", assistant.Role)
	}
	if len(assistant.Content) != 1 {
		t.Fatalf("expected 1 assistant content block, got %d", len(assistant.Content))
	}
	toolUse, ok := assistant.Content[0].(*types.ContentBlockMemberToolUse)
	if !ok {
		t.Fatalf("expected tool use content block, got %#v", assistant.Content[0])
	}
	if got := aws.ToString(toolUse.Value.ToolUseId); got != "tool-1" {
		t.Errorf("ToolUseId = %q, want tool-1", got)
	}
	if got := aws.ToString(toolUse.Value.Name); got != "kubectl" {
		t.Errorf("Name = %q, want kubectl", got)
	}
}

func TestBedrockSendRetriesWithoutDuplicatingHistory(t *testing.T) {
	var calls int
	fake := &fakeBedrockRuntime{
		converseFn: func(ctx context.Context, params *bedrockruntime.ConverseInput) (*bedrockruntime.ConverseOutput, error) {
			calls++
			if calls == 1 {
				return nil, &types.ThrottlingException{Message: aws.String("rate exceeded")}
			}
			return &bedrockruntime.ConverseOutput{
				Output: &types.ConverseOutputMemberMessage{
					Value: types.Message{
						Role: types.ConversationRoleAssistant,
						Content: []types.ContentBlock{
							&types.ContentBlockMemberText{Value: "ok"},
						},
					},
				},
			}, nil
		},
	}
	chat := newTestBedrockChat(fake)
	retrying := NewRetryChat[Chat](chat, RetryConfig{
		MaxAttempts:    3,
		InitialBackoff: time.Millisecond,
		MaxBackoff:     2 * time.Millisecond,
		BackoffFactor:  1,
		Jitter:         false,
	})

	if _, err := retrying.Send(context.Background(), "hello"); err != nil {
		t.Fatalf("Send returned unexpected error after retry: %v", err)
	}
	if calls != 2 {
		t.Fatalf("Converse called %d times, want 2", calls)
	}
	if len(chat.messages) != 2 {
		t.Fatalf("expected 2 messages (user + assistant), got %d: %+v", len(chat.messages), chat.messages)
	}
	if len(fake.lastConverseMessages) != 1 {
		t.Fatalf("retried request must contain the user message exactly once, got %d messages", len(fake.lastConverseMessages))
	}
}
