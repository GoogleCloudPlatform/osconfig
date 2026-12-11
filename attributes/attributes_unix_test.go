//  Copyright 2026 Google Inc. All Rights Reserved.
//
//  Licensed under the Apache License, Version 2.0 (the "License");
//  you may not use this file except in compliance with the License.
//  You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
//  Unless required by applicable law or agreed to in writing, software
//  distributed under the License is distributed on an "AS IS" BASIS,
//  WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
//  See the License for the specific language governing permissions and
//  limitations under the License.

//go:build !windows
// +build !windows

package attributes

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
)

func TestPostAttributeTransientSyscallErrors(t *testing.T) {
	errs := []struct {
		name string
		err  error
	}{
		{"ECONNRESET", syscall.ECONNRESET},
		{"ECONNREFUSED", syscall.ECONNREFUSED},
		{"ECONNABORTED", syscall.ECONNABORTED},
		{"EPIPE", syscall.EPIPE},
	}

	for _, tc := range errs {
		t.Run(tc.name, func(t *testing.T) {
			snapshotRetryState(t)
			sleepWithContext = noopSleep

			var attempts int32
			httpClient = &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if atomic.AddInt32(&attempts, 1) == 1 {
						return nil, tc.err
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Status:     "200 OK",
						Body:       io.NopCloser(strings.NewReader("")),
					}, nil
				}),
			}

			if err := PostAttribute(context.Background(), "http://example.invalid/attr", "data"); err != nil {
				t.Fatalf("expected retry to succeed for %s, got error: %v", tc.name, err)
			}
			if got := atomic.LoadInt32(&attempts); got != 2 {
				t.Errorf("got %d attempts, want 2", got)
			}
		})
	}
}
