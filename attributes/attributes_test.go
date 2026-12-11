//  Copyright 2019 Google Inc. All Rights Reserved.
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

package attributes

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GoogleCloudPlatform/guest-logging-go/logger"
	"github.com/GoogleCloudPlatform/osconfig/packages"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func snapshotRetryState(t *testing.T) {
	t.Helper()
	origClient := httpClient
	origSleep := sleepWithContext
	origBackoff := retryBackoff
	origDeadline := retryDeadline

	t.Cleanup(func() {
		httpClient = origClient
		sleepWithContext = origSleep
		retryBackoff = origBackoff
		retryDeadline = origDeadline
	})
}

func noopSleep(context.Context, time.Duration) error {
	return nil
}

type fakeNetError struct {
	timeout   bool
	temporary bool
}

func (e fakeNetError) Error() string   { return "fake network error" }
func (e fakeNetError) Timeout() bool   { return e.timeout }
func (e fakeNetError) Temporary() bool { return e.temporary }

func TestPostAttributeHappyCase(t *testing.T) {
	testData := "test bytes"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := new(bytes.Buffer)
		buf.ReadFrom(r.Body)
		newStr := buf.String()

		if strings.Compare(testData, newStr) != 0 {
			// this is just a way to notify client that the data
			// recieved was different than what was sent
			w.WriteHeader(http.StatusExpectationFailed)
		} else {
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer ts.Close()
	if err := PostAttribute(context.Background(), ts.URL, testData); err != nil {
		// PostAttribute throw error if status is not 200
		t.Errorf("test failed, should not be an error; got(%s)", err.Error())
	}
}

func TestPostAttributeInvalidUrl(t *testing.T) {
	err := PostAttribute(context.Background(), "http://foo.com/ctl\x80", "")
	if err == nil {
		t.Errorf("test failed, Should be an error")
	}
}

func TestPostAttributeStatusNotOk(t *testing.T) {
	var attempts int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attempts, 1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer ts.Close()
	err := PostAttribute(context.Background(), ts.URL, "")
	if err == nil || !strings.Contains(err.Error(), "400 Bad Request") {
		t.Errorf("test failed, Should be (400 bad request; got(%+v))", err)
	}
	if got := atomic.LoadInt32(&attempts); got != 1 {
		t.Errorf("expected no retries for 400 Bad Request, got %d attempts", got)
	}
}

func TestPostAttributeTransientHTTPStatusRetries(t *testing.T) {
	statuses := []int{
		http.StatusTooManyRequests,
		http.StatusRequestTimeout,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout,
	}

	for _, status := range statuses {
		t.Run(fmt.Sprintf("%d %s", status, http.StatusText(status)), func(t *testing.T) {
			snapshotRetryState(t)
			var sleeps []time.Duration
			sleepWithContext = func(ctx context.Context, d time.Duration) error {
				sleeps = append(sleeps, d)
				return nil
			}

			const payload = "attribute-payload"
			var attempts int32
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Metadata-Flavor") != "Google" {
					t.Errorf("missing Metadata-Flavor header")
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("failed to read request body: %v", err)
				}
				if string(body) != payload {
					t.Errorf("attempt body = %q, want %q", string(body), payload)
				}
				if atomic.AddInt32(&attempts, 1) < 3 {
					w.WriteHeader(status)
					w.Write([]byte("transient error"))
					return
				}
				w.WriteHeader(http.StatusOK)
			}))
			defer ts.Close()

			if err := PostAttribute(context.Background(), ts.URL, payload); err != nil {
				t.Fatalf("PostAttribute() unexpected error: %v", err)
			}
			if got := atomic.LoadInt32(&attempts); got != 3 {
				t.Errorf("attempts = %d, want 3", got)
			}
			if len(sleeps) != 2 || sleeps[0] != 5*time.Second || sleeps[1] != 5*time.Second {
				t.Errorf("sleeps = %v, want [5s 5s]", sleeps)
			}
		})
	}
}

func TestPostAttributeNonTransientHTTPStatusDoesNotRetry(t *testing.T) {
	statuses := []int{
		http.StatusBadRequest,
		http.StatusUnauthorized,
		http.StatusForbidden,
		http.StatusNotFound,
		http.StatusRequestEntityTooLarge,
		http.StatusNotImplemented,
	}

	for _, status := range statuses {
		t.Run(http.StatusText(status), func(t *testing.T) {
			snapshotRetryState(t)
			sleepCalled := false
			sleepWithContext = func(ctx context.Context, d time.Duration) error {
				sleepCalled = true
				return nil
			}

			var attempts int32
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				atomic.AddInt32(&attempts, 1)
				w.WriteHeader(status)
			}))
			defer ts.Close()

			if err := PostAttribute(context.Background(), ts.URL, "data"); err == nil {
				t.Fatalf("expected error for status %d, got nil", status)
			}
			if got := atomic.LoadInt32(&attempts); got != 1 {
				t.Errorf("attempts = %d, want 1", got)
			}
			if sleepCalled {
				t.Errorf("sleep should not have been called for non-transient status %d", status)
			}
		})
	}
}

func TestPostAttributeTransientTransportErrors(t *testing.T) {
	tests := []struct {
		name      string
		err       error
		wantRetry bool
	}{
		{"EOF", io.EOF, true},
		{"ErrUnexpectedEOF", io.ErrUnexpectedEOF, true},
		{"net timeout", fakeNetError{timeout: true}, true},
		{"net temporary", fakeNetError{temporary: true}, true},
		{"context canceled", context.Canceled, false},
		{"permanent error", errors.New("permanent failure"), false},
	}

	for _, tc := range tests {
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

			err := PostAttribute(context.Background(), "http://example.invalid/attr", "data")
			if tc.wantRetry {
				if err != nil {
					t.Fatalf("expected retry to succeed for %s, got error: %v", tc.name, err)
				}
				if got := atomic.LoadInt32(&attempts); got != 2 {
					t.Errorf("attempts = %d, want 2", got)
				}
			} else {
				if err == nil {
					t.Fatalf("expected error for %s, got nil", tc.name)
				}
				if got := atomic.LoadInt32(&attempts); got != 1 {
					t.Errorf("attempts = %d, want 1", got)
				}
			}
		})
	}
}

func TestPostAttributeExhaustsRetryDeadline(t *testing.T) {
	snapshotRetryState(t)
	retryDeadline = 50 * time.Millisecond
	retryBackoff = 15 * time.Millisecond

	var attempts int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attempts, 1)
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte("rate limited"))
	}))
	defer ts.Close()

	err := PostAttribute(context.Background(), ts.URL, "data")
	if err == nil {
		t.Fatalf("expected error after exhausting retry deadline, got nil")
	}
	if !strings.Contains(err.Error(), "429 Too Many Requests") || !strings.Contains(err.Error(), "rate limited") {
		t.Errorf("unexpected error message: %v", err)
	}
	if got := atomic.LoadInt32(&attempts); got < 2 {
		t.Errorf("expected at least 2 attempts before deadline, got %d", got)
	}
}

func TestPostAttributeContextCanceledDuringRetrySleep(t *testing.T) {
	snapshotRetryState(t)
	ctx, cancel := context.WithCancel(context.Background())
	sleepWithContext = func(ctx context.Context, d time.Duration) error {
		cancel()
		return defaultSleepWithContext(ctx, d)
	}

	var attempts int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attempts, 1)
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer ts.Close()

	err := PostAttribute(ctx, ts.URL, "data")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got: %v", err)
	}
	if got := atomic.LoadInt32(&attempts); got != 1 {
		t.Errorf("attempts = %d, want 1", got)
	}
}

func TestPostAttributeRetriesDoNotLogErrors(t *testing.T) {
	snapshotRetryState(t)
	sleepWithContext = noopSleep

	var mu sync.Mutex
	var entries []logger.LogEntry
	var logBuf bytes.Buffer
	if err := logger.Init(context.Background(), logger.LogOpts{
		LoggerName:          "attributes_test",
		DisableLocalLogging: true,
		DisableCloudLogging: true,
		Writers:             []io.Writer{&logBuf},
		FormatFunction: func(e logger.LogEntry) string {
			mu.Lock()
			entries = append(entries, e)
			mu.Unlock()
			return e.Message + "\n"
		},
	}); err != nil {
		t.Fatalf("logger.Init failed: %v", err)
	}

	var attempts int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&attempts, 1) < 3 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	if err := PostAttribute(context.Background(), ts.URL, "data"); err != nil {
		t.Fatalf("PostAttribute() unexpected error: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(entries) != 2 {
		t.Fatalf("expected 2 info log entries, got %d: %+v", len(entries), entries)
	}
	for _, e := range entries {
		if e.Severity != logger.Info {
			t.Errorf("retry logged with severity %v (message: %q); expected Info", e.Severity, e.Message)
		}
	}
}

func TestPostAttributeCompressedhappyCase(t *testing.T) {
	td := packages.Packages{
		Apt: []*packages.PkgInfo{
			{
				Version: "1.2.3",
				Name:    "test-package",
				Arch:    "amd64",
			},
		},
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusExpectationFailed)
			w.Write([]byte("error reading body"))
			return
		}

		pkg, err := getDecompressPackageInfo(string(body))
		if err != nil {
			w.WriteHeader(http.StatusExpectationFailed)
			w.Write([]byte(err.Error()))
			return
		}
		if td.Apt[0].Name != pkg.Apt[0].Name {
			w.WriteHeader(http.StatusExpectationFailed)
			w.Write([]byte(fmt.Sprintf("assert failed! expected(%s)! got(%s)!", td.Apt[0].Name, pkg.Apt[0].Name)))
		}
		if td.Apt[0].Version != pkg.Apt[0].Version {
			w.WriteHeader(http.StatusExpectationFailed)
			w.Write([]byte(fmt.Sprintf("assert failed! expected(%s)! got(%s)!", td.Apt[0].Version, pkg.Apt[0].Version)))
		}
		if td.Apt[0].Arch != pkg.Apt[0].Arch {
			w.WriteHeader(http.StatusExpectationFailed)
			w.Write([]byte(fmt.Sprintf("assert failed! expected(%s)! got(%s)!", td.Apt[0].Arch, pkg.Apt[0].Arch)))
		}
	}))
	defer ts.Close()

	err := PostAttributeCompressed(context.Background(), ts.URL, td)
	if err != nil {
		t.Errorf("test failed, should not be an error; got(%v)", err)
	}
}

func TestPostAttributeCompressedRetriesOn429(t *testing.T) {
	snapshotRetryState(t)
	sleepWithContext = noopSleep

	td := packages.Packages{
		Apt: []*packages.PkgInfo{
			{
				Version: "1.2.3",
				Name:    "test-package",
				Arch:    "amd64",
			},
		},
	}

	var attempts int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("error reading body: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if atomic.AddInt32(&attempts, 1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		pkg, err := getDecompressPackageInfo(string(body))
		if err != nil {
			t.Errorf("failed to decompress retried body: %v", err)
			w.WriteHeader(http.StatusExpectationFailed)
			return
		}
		if len(pkg.Apt) != 1 || pkg.Apt[0].Name != td.Apt[0].Name {
			t.Errorf("unexpected package payload on retry: %+v", pkg)
			w.WriteHeader(http.StatusExpectationFailed)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	if err := PostAttributeCompressed(context.Background(), ts.URL, td); err != nil {
		t.Fatalf("PostAttributeCompressed() unexpected error: %v", err)
	}
	if got := atomic.LoadInt32(&attempts); got != 2 {
		t.Errorf("attempts = %d, want 2", got)
	}
}

func getDecompressPackageInfo(encoded string) (*packages.Packages, error) {
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("Error decoding base64: %+v", err)
	}

	gzipReader, err := gzip.NewReader(bytes.NewReader(decoded))
	if err != nil {
		return nil, fmt.Errorf("Error creating gzip reader: %+v", err)
	}
	defer gzipReader.Close()

	var buf bytes.Buffer
	if _, err := io.Copy(&buf, gzipReader); err != nil {
		return nil, fmt.Errorf("Error reading gzip data: %+v", err)
	}

	var pkgs packages.Packages
	if err := json.Unmarshal(buf.Bytes(), &pkgs); err != nil {
		return nil, fmt.Errorf("Error unmarshalling json data: %+v", err)
	}

	return &pkgs, nil
}
