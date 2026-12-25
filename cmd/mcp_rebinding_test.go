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

package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRejectNonLocalHosts(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	for _, tc := range []struct {
		listen, host, origin string
		want                 int
	}{
		{"localhost:9080", "localhost:9080", "", http.StatusOK},
		{"localhost:9080", "127.0.0.1:9080", "http://localhost:9080", http.StatusOK},
		{"127.0.0.1:9080", "[::1]:9080", "", http.StatusOK},
		{"localhost:9080", "attacker.example:9080", "", http.StatusForbidden},
		{"localhost:9080", "attacker.example:9080", "http://attacker.example:9080", http.StatusForbidden},
		{"localhost:9080", "localhost:9080", "http://attacker.example:9080", http.StatusForbidden},
		{"localhost:9080", "localhost:9080", "null", http.StatusForbidden},
		// Not a loopback listener: left to authentication, as documented.
		{"0.0.0.0:9080", "mcp.example.com", "https://app.example.com", http.StatusOK},
		{":9080", "mcp.example.com", "", http.StatusOK},
	} {
		req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		req.Host = tc.host
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		rec := httptest.NewRecorder()
		rejectNonLocalHosts(tc.listen, ok).ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("listen=%q host=%q origin=%q: got %d, want %d", tc.listen, tc.host, tc.origin, rec.Code, tc.want)
		}
	}
}
