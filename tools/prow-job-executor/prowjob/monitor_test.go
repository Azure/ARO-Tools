// Copyright 2025 Microsoft Corporation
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

package prowjob

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"

	prowgangway "sigs.k8s.io/prow/pkg/gangway"
)

// newTestServers spins up fake gangway (submit) and prow (status) endpoints.
// Each submission gets a sequentially numbered job ID ("job-1", "job-2", ...)
// whose reported state is taken from states, in order (the last entry repeats
// once exhausted).
func newTestServers(t *testing.T, states []string) (client *Client, submitCount *int32) {
	t.Helper()

	var submits int32
	var prowSrv *httptest.Server

	gangwaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&submits, 1)
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"id":"job-%d"}`, n)
	}))
	t.Cleanup(gangwaySrv.Close)

	prowSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("prowjob")
		var idx int
		_, _ = fmt.Sscanf(id, "job-%d", &idx)
		idx-- // job-1 -> states[0]
		if idx < 0 {
			idx = 0
		}
		if idx >= len(states) {
			idx = len(states) - 1
		}
		state := states[idx]
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, "status:\n  state: %s\n  url: https://prow.ci.openshift.org/view/gs/bucket/%s\nspec:\n  job: test-job\n", state, id)
	}))
	t.Cleanup(prowSrv.Close)

	c := NewClient("test-token", gangwaySrv.URL, prowSrv.URL)
	return c, &submits
}

func TestExecuteAndWaitFailsWithMarkerWhenEligible(t *testing.T) {
	client, submitCount := newTestServers(t, []string{"failure"})

	var markerChecks int32
	m := NewMonitor(client, MonitorConfig{
		PollInterval:         time.Millisecond,
		Timeout:              time.Second,
		NotFoundGracePeriod:  DefaultNotFoundGracePeriod,
		GatePromotion:        true,
		AllowEV2Retry:        true,
		AbortOnCancel:        false,
		MaxAutoRetryFailures: DefaultMaxEV2AutoRetryFailures,
	})
	m.checkRetryMarker = func(ctx context.Context, jobURL string, maxAutoRetryFailures int) (RetryEligibility, error) {
		atomic.AddInt32(&markerChecks, 1)
		if !strings.Contains(jobURL, "job-1") {
			t.Fatalf("expected marker check against the failed job, got %q", jobURL)
		}
		return KnownIssueEligible, nil
	}

	err := m.ExecuteAndWait(testContext(), logr.Discard(), &prowgangway.CreateJobExecutionRequest{})
	if err == nil {
		t.Fatal("expected an error even when the failure is retry-eligible - prow-job-executor never resubmits the job itself")
	}
	var retryable *EV2RetryableError
	if !errors.As(err, &retryable) {
		t.Fatalf("expected an EV2RetryableError so EV2's automatedRetry can match on it, got: %v", err)
	}
	if !strings.Contains(err.Error(), EV2RetryableMarker) {
		t.Fatalf("expected the error text to contain %q, got %q", EV2RetryableMarker, err.Error())
	}
	if got := atomic.LoadInt32(submitCount); got != 1 {
		t.Fatalf("expected exactly 1 submission (prow-job-executor must not resubmit), got %d", got)
	}
	if got := atomic.LoadInt32(&markerChecks); got != 1 {
		t.Fatalf("expected exactly 1 marker check, got %d", got)
	}
}

func TestExecuteAndWaitFailsWithInfraMarkerWhenNoStepRanTests(t *testing.T) {
	client, submitCount := newTestServers(t, []string{"failure"})

	m := NewMonitor(client, MonitorConfig{
		PollInterval:         time.Millisecond,
		Timeout:              time.Second,
		NotFoundGracePeriod:  DefaultNotFoundGracePeriod,
		GatePromotion:        true,
		AllowEV2Retry:        true,
		AbortOnCancel:        false,
		MaxAutoRetryFailures: DefaultMaxEV2AutoRetryFailures,
	})
	m.checkRetryMarker = func(ctx context.Context, jobURL string, maxAutoRetryFailures int) (RetryEligibility, error) {
		return InfraPreconditionEligible, nil
	}

	err := m.ExecuteAndWait(testContext(), logr.Discard(), &prowgangway.CreateJobExecutionRequest{})
	if err == nil {
		t.Fatal("expected an error even when the failure is retry-eligible - prow-job-executor never resubmits the job itself")
	}
	var infraRetryable *EV2InfraRetryableError
	if !errors.As(err, &infraRetryable) {
		t.Fatalf("expected an EV2InfraRetryableError so EV2's automatedRetry can match on it, got: %v", err)
	}
	if !strings.Contains(err.Error(), EV2InfraRetryableMarker) {
		t.Fatalf("expected the error text to contain %q, got %q", EV2InfraRetryableMarker, err.Error())
	}
	if got := atomic.LoadInt32(submitCount); got != 1 {
		t.Fatalf("expected exactly 1 submission (prow-job-executor must not resubmit), got %d", got)
	}
}

func TestExecuteAndWaitFailsPlainWhenMarkerAbsent(t *testing.T) {
	client, submitCount := newTestServers(t, []string{"failure"})

	m := NewMonitor(client, MonitorConfig{
		PollInterval:         time.Millisecond,
		Timeout:              time.Second,
		NotFoundGracePeriod:  DefaultNotFoundGracePeriod,
		GatePromotion:        true,
		AllowEV2Retry:        true,
		AbortOnCancel:        false,
		MaxAutoRetryFailures: DefaultMaxEV2AutoRetryFailures,
	})
	m.checkRetryMarker = func(ctx context.Context, jobURL string, maxAutoRetryFailures int) (RetryEligibility, error) {
		return NotEligible, nil
	}

	err := m.ExecuteAndWait(testContext(), logr.Discard(), &prowgangway.CreateJobExecutionRequest{})
	if err == nil {
		t.Fatal("expected the job failure to propagate when no marker is found, got nil")
	}
	var retryable *EV2RetryableError
	if errors.As(err, &retryable) {
		t.Fatalf("expected a plain error (not EV2-retryable) when the failure is not eligible, got: %v", err)
	}
	var infraRetryable *EV2InfraRetryableError
	if errors.As(err, &infraRetryable) {
		t.Fatalf("expected a plain error (not EV2-infra-retryable) when the failure is not eligible, got: %v", err)
	}
	if got := atomic.LoadInt32(submitCount); got != 1 {
		t.Fatalf("expected exactly 1 submission, got %d", got)
	}
}

// TestWaitForCompletionFailsAfterGracePeriodOn404 verifies that a status endpoint
// returning a persistent 404 (e.g. the job was garbage-collected and will never appear)
// makes the monitor fail once the 404s outlast notFoundGracePeriod, rather than logging
// and polling until the whole --timeout elapses.
func TestWaitForCompletionFailsAfterGracePeriodOn404(t *testing.T) {
	prowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(prowSrv.Close)

	client := NewClient("test-token", "http://unused", prowSrv.URL)
	client.statusBackoff = fastBackoff() // decouple this test from GetJobStatus's own real-time retry delay
	const (
		gracePeriod = 50 * time.Millisecond
		// Generous relative to gracePeriod so a pass can't be confused with the
		// overall-timeout path; a failure here should return well before this deadline.
		timeout = 30 * time.Second
	)
	m := NewMonitor(client, MonitorConfig{
		PollInterval:         time.Millisecond,
		Timeout:              timeout,
		NotFoundGracePeriod:  gracePeriod,
		MaxAutoRetryFailures: DefaultMaxEV2AutoRetryFailures,
	})

	start := time.Now()
	err := m.WaitForCompletion(testContext(), logr.Discard(), "job-1")
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("expected an error for a persistently 404ing job, got nil")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected the error to mention the job wasn't found, got: %v", err)
	}
	if elapsed < gracePeriod {
		t.Fatalf("expected to wait out at least the %v grace period, took %v", gracePeriod, elapsed)
	}
	if elapsed >= timeout {
		t.Fatalf("expected to fail well before the %v timeout, took %v", timeout, elapsed)
	}
}

// TestWaitForCompletionToleratesTransient404 verifies that a run of 404s shorter than
// notFoundGracePeriod - e.g. a brief Prow/OCP maintenance window - does not fail the job,
// as long as the status endpoint recovers before the grace period elapses.
func TestWaitForCompletionToleratesTransient404(t *testing.T) {
	var requests int32
	prowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&requests, 1)
		// 404 for exactly one full GetJobStatus attempt budget (fastBackoffSteps
		// requests), so the first external poll exhausts its own retries and reports a
		// 404 to the monitor; every request after that succeeds, simulating the
		// maintenance window clearing before the next poll.
		if n <= fastBackoffSteps {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "status:\n  state: success\n  url: https://prow.ci.openshift.org/view/gs/bucket/job-1\nspec:\n  job: test-job\n")
	}))
	t.Cleanup(prowSrv.Close)

	client := NewClient("test-token", "http://unused", prowSrv.URL)
	client.statusBackoff = fastBackoff() // decouple this test from GetJobStatus's own real-time retry delay
	// The grace period comfortably outlasts the one 404'd poll above, and the overall
	// timeout comfortably outlasts the grace period, so a bug that fails fast on the
	// first 404 (rather than tolerating it) is what this test catches.
	m := NewMonitor(client, MonitorConfig{
		PollInterval:         10 * time.Millisecond,
		Timeout:              30 * time.Second,
		NotFoundGracePeriod:  time.Second,
		MaxAutoRetryFailures: DefaultMaxEV2AutoRetryFailures,
	})

	err := m.WaitForCompletion(testContext(), logr.Discard(), "job-1")
	if err != nil {
		t.Fatalf("expected the job to succeed once the transient 404s clear, got: %v", err)
	}
}

func TestExecuteAndWaitSkipsMarkerCheckWhenNotAllowed(t *testing.T) {
	client, submitCount := newTestServers(t, []string{"failure"})

	m := NewMonitor(client, MonitorConfig{
		PollInterval:         time.Millisecond,
		Timeout:              time.Second,
		NotFoundGracePeriod:  DefaultNotFoundGracePeriod,
		GatePromotion:        true,
		AbortOnCancel:        false,
		MaxAutoRetryFailures: DefaultMaxEV2AutoRetryFailures,
	})
	m.checkRetryMarker = func(ctx context.Context, jobURL string, maxAutoRetryFailures int) (RetryEligibility, error) {
		t.Fatal("checkRetryMarker should not be called when allowEV2Retry is false")
		return NotEligible, nil
	}

	err := m.ExecuteAndWait(testContext(), logr.Discard(), &prowgangway.CreateJobExecutionRequest{})
	if err == nil {
		t.Fatal("expected the job failure to propagate")
	}
	if got := atomic.LoadInt32(submitCount); got != 1 {
		t.Fatalf("expected exactly 1 submission, got %d", got)
	}
}
