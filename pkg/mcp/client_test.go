// Copyright 2025 Google LLC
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

package mcp

import (
	"testing"

	mcp "github.com/mark3labs/mcp-go/mcp"
)

func TestProcessToolResponseStructuredContent(t *testing.T) {
	const noText = "Tool executed successfully, but no text content was returned"

	tests := []struct {
		name   string
		result *mcp.CallToolResult
		want   string
	}{
		{
			name: "structured content with no content blocks",
			result: &mcp.CallToolResult{
				StructuredContent: map[string]any{
					"results": []any{map[string]any{"name": "checkout", "replicas": 3}},
				},
			},
			want: `{"results":[{"name":"checkout","replicas":3}]}`,
		},
		{
			name: "empty list is retained",
			result: &mcp.CallToolResult{
				StructuredContent: map[string]any{"results": []any{}},
			},
			want: `{"results":[]}`,
		},
		{
			name:   "empty object is retained",
			result: &mcp.CallToolResult{StructuredContent: map[string]any{}},
			want:   `{}`,
		},
		{
			name: "text content wins over structured content",
			result: &mcp.CallToolResult{
				Content:           []mcp.Content{mcp.NewTextContent("hello")},
				StructuredContent: map[string]any{"a": 1},
			},
			want: "hello",
		},
		{
			name:   "neither form present keeps the fallback",
			result: &mcp.CallToolResult{},
			want:   noText,
		},
		{
			name: "error path is unchanged",
			result: &mcp.CallToolResult{
				IsError:           true,
				Content:           []mcp.Content{mcp.NewTextContent("boom")},
				StructuredContent: map[string]any{"a": 1},
			},
			want: `{"error": true, "message": "boom", "status": "failed"}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := processToolResponse(tt.result)
			if err != nil {
				t.Fatalf("processToolResponse() error = %v", err)
			}
			if got != tt.want {
				t.Errorf("processToolResponse() = %q, want %q", got, tt.want)
			}
		})
	}
}
