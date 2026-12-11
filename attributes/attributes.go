//  Copyright 2018 Google Inc. All Rights Reserved.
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

// Package attributes posts data to Guest Attributes.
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
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/GoogleCloudPlatform/osconfig/clog"
)

var (
	httpClient       = &http.Client{Timeout: 60 * time.Second}
	retryBackoff     = 5 * time.Second
	retryDeadline    = 2 * time.Minute
	sleepWithContext = defaultSleepWithContext
)

func defaultSleepWithContext(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return ctx.Err()
	}
}

func isTransientHTTPStatus(statusCode int) bool {
	switch statusCode {
	case http.StatusRequestTimeout,
		http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

func isTransientError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	if isTransientSyscallError(err) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	var tempErr interface{ Temporary() bool }
	if errors.As(err, &tempErr) && tempErr.Temporary() {
		return true
	}
	return false
}

func newBodyReader(body string) io.Reader {
	if body == "" {
		return nil
	}
	return strings.NewReader(body)
}

func postAttributeOnce(ctx context.Context, url, body string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, url, newBodyReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Add("Metadata-Flavor", "Google")

	resp, err := httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		b, readErr := io.ReadAll(resp.Body)
		responseErr := fmt.Sprintf(`received status code %q for request "%s %s"`, resp.Status, req.Method, req.URL.String())
		if readErr == nil {
			responseErr = fmt.Sprintf("%s\n Error response: %s", responseErr, string(b))
		}
		return resp.StatusCode, fmt.Errorf("%s", responseErr)
	}

	// Drain the response body so net/http can reuse the underlying keep-alive connection.
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, nil
}

// PostAttribute posts data to Guest Attributes, retrying transient errors
// (such as HTTP 429, 408, 5xx, and temporary network failures) with constant
// backoff up to a 2-minute deadline.
func PostAttribute(ctx context.Context, url, body string) error {
	if ctx == nil {
		ctx = context.Background()
	}

	retryCtx, cancel := context.WithTimeout(ctx, retryDeadline)
	defer cancel()

	for attempt := 1; ; attempt++ {
		statusCode, err := postAttributeOnce(retryCtx, url, body)
		if err == nil {
			return nil
		}

		if retryCtx.Err() != nil {
			return err
		}

		if !isTransientHTTPStatus(statusCode) && !(statusCode == 0 && isTransientError(err)) {
			return err
		}

		clog.Infof(retryCtx, "Transient error posting attribute to %s (attempt %d), retrying in %s: %v", url, attempt, retryBackoff, err)
		if sleepErr := sleepWithContext(retryCtx, retryBackoff); sleepErr != nil {
			if ctx.Err() != nil {
				return sleepErr
			}
			return err
		}
	}
}

// PostAttributeCompressed compresses and posts data to Guest Attributes.
func PostAttributeCompressed(ctx context.Context, url string, body any) error {
	buf := &bytes.Buffer{}
	b := base64.NewEncoder(base64.StdEncoding, buf)
	zw := gzip.NewWriter(b)
	w := json.NewEncoder(zw)
	if err := w.Encode(body); err != nil {
		return err
	}

	if err := zw.Close(); err != nil {
		return err
	}
	if err := b.Close(); err != nil {
		return err
	}

	return PostAttribute(ctx, url, buf.String())
}
