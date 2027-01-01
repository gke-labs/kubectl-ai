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
	"strings"
	"testing"
	"time"

	"github.com/GoogleCloudPlatform/kubectl-ai/pkg/api"
)

func TestNewClient(t *testing.T) {
	_, err := NewClient(context.Background(), "gemini")
	if err == nil || err.Error() != "GEMINI_API_KEY environment variable not set" {
		t.Fatalf("Unexpected error: %v", err)
	}

	_, err = NewClient(context.Background(), "invalid")
	if err == nil || !strings.Contains(err.Error(), "provider \"invalid\" not registered") {
		t.Fatalf("Unexpected error: %v", err)
	}
}

// fakeStreamingChat is a minimal Chat used to test retryChat.SendStreaming.
type fakeStreamingChat struct {
	sendStreamingCalls int
	failAttempts       int
	failErr            error
	retryable          bool
	stream             ChatResponseIterator
}

func (f *fakeStreamingChat) Send(ctx context.Context, contents ...any) (ChatResponse, error) {
	return nil, errors.New("not implemented")
}

func (f *fakeStreamingChat) SendStreaming(ctx context.Context, contents ...any) (ChatResponseIterator, error) {
	f.sendStreamingCalls++
	if f.sendStreamingCalls <= f.failAttempts {
		return nil, f.failErr
	}
	return f.stream, nil
}

func (f *fakeStreamingChat) SetFunctionDefinitions(functionDefinitions []*FunctionDefinition) error {
	return nil
}

func (f *fakeStreamingChat) IsRetryableError(err error) bool {
	return f.retryable
}

func (f *fakeStreamingChat) Initialize(messages []*api.Message) error {
	return nil
}

func TestRetryChatSendStreaming(t *testing.T) {
	retryConfig := RetryConfig{
		MaxAttempts:    3,
		InitialBackoff: time.Millisecond,
		MaxBackoff:     2 * time.Millisecond,
		BackoffFactor:  1,
		Jitter:         false,
	}

	t.Run("retries retryable errors and returns the stream", func(t *testing.T) {
		served := false
		stream := func(yield func(ChatResponse, error) bool) {
			served = true
		}
		fake := &fakeStreamingChat{
			failAttempts: 2,
			failErr:      &APIError{StatusCode: 429, Message: "throttled"},
			retryable:    true,
			stream:       stream,
		}

		chat := NewRetryChat[Chat](fake, retryConfig)
		got, err := chat.SendStreaming(context.Background(), "hello")
		if err != nil {
			t.Fatalf("SendStreaming returned unexpected error: %v", err)
		}
		if got == nil {
			t.Fatalf("expected a non-nil stream iterator")
		}
		if fake.sendStreamingCalls != 3 {
			t.Errorf("SendStreaming called %d times, want 3", fake.sendStreamingCalls)
		}
		for range got {
		}
		if !served {
			t.Errorf("returned stream iterator was not usable")
		}
	})

	t.Run("does not retry non-retryable errors", func(t *testing.T) {
		fake := &fakeStreamingChat{
			failAttempts: 5,
			failErr:      errors.New("invalid request"),
			retryable:    false,
			stream:       func(yield func(ChatResponse, error) bool) {},
		}

		chat := NewRetryChat[Chat](fake, retryConfig)
		if _, err := chat.SendStreaming(context.Background(), "hello"); err == nil {
			t.Fatalf("expected an error, got nil")
		}
		if fake.sendStreamingCalls != 1 {
			t.Errorf("SendStreaming called %d times, want 1", fake.sendStreamingCalls)
		}
	})

	t.Run("gives up after MaxAttempts", func(t *testing.T) {
		fake := &fakeStreamingChat{
			failAttempts: 10,
			failErr:      &APIError{StatusCode: 503, Message: "unavailable"},
			retryable:    true,
			stream:       func(yield func(ChatResponse, error) bool) {},
		}

		chat := NewRetryChat[Chat](fake, retryConfig)
		_, err := chat.SendStreaming(context.Background(), "hello")
		if err == nil {
			t.Fatalf("expected an error, got nil")
		}
		if !strings.Contains(err.Error(), "after 3 attempts") {
			t.Errorf("unexpected error: %v", err)
		}
		if fake.sendStreamingCalls != 3 {
			t.Errorf("SendStreaming called %d times, want 3", fake.sendStreamingCalls)
		}
	})
}
