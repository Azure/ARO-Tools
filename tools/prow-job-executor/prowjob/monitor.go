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
	"fmt"
	"time"

	"github.com/go-logr/logr"

	prowjobs "sigs.k8s.io/prow/pkg/apis/prowjobs/v1"
	prowgangway "sigs.k8s.io/prow/pkg/gangway"
)

// JobFailedError indicates a Prow job completed in the "failure" state - as
// opposed to "error" or "aborted", which usually indicate an infra problem or
// a cancellation rather than a test failure. Timeouts are reported separately
// as plain errors, not as JobFailedError. Only jobs that failed this way are
// candidates for the EV2 auto-retry, since that's the class of failure the
// allow-retry test label and finished.json retry metadata are about (see
// AROSLSRE-1721).
type JobFailedError struct {
	ProwExecutionID string
	JobURL          string
}

func (e *JobFailedError) Error() string {
	return fmt.Sprintf("job %s failed - check the Prow UI for detailed logs: %s", e.ProwExecutionID, e.JobURL)
}

// EV2RetryableMarker is the fixed, matchable substring prow-job-executor emits when a
// gating job failure is eligible for an automatic EV2 retry (see ev2RetryEligible). The
// EV2 gating step's pipeline.yaml configures automatedRetry.errorContainsAny with this
// marker, so EV2 - not prow-job-executor - re-runs the whole step from scratch when it
// sees the marker in the step's captured error output. prow-job-executor never resubmits
// the job itself; it only decides whether the failure qualifies and surfaces that
// decision through the error text.
const EV2RetryableMarker = "ev2-retryable-known-issue-failure"

// EV2RetryableError wraps a job failure that finished.json's metadata marks as safe to
// auto-retry. Its Error() text always contains EV2RetryableMarker, so EV2's
// automatedRetry.errorContainsAny can match on it and re-run the gating step.
type EV2RetryableError struct {
	Cause error
}

func (e *EV2RetryableError) Error() string {
	return fmt.Sprintf("%s: %s", EV2RetryableMarker, e.Cause.Error())
}

func (e *EV2RetryableError) Unwrap() error {
	return e.Cause
}

// EV2InfraRetryableMarker is the fixed, matchable substring prow-job-executor emits when a
// gating job failed in a shared multi-stage pre-step (e.g. aro-hcp-lease-acquire exhausting
// the e2e slot pool) before the aro-hcp-tests binary ever ran, and so is eligible for the
// same bounded, single automatic EV2 retry as a KnownIssueEligible failure - see
// InfraPreconditionEligible. Kept distinct from EV2RetryableMarker (rather than reusing it)
// so the two retry causes stay independently observable in the step's captured output.
const EV2InfraRetryableMarker = "ev2-retryable-infra-precondition-failure"

// EV2InfraRetryableError wraps a job failure where no step's finished.json ever reported
// aro-hcp-tests results at all, meaning the failure happened before any test could run.
// Its Error() text always contains EV2InfraRetryableMarker, so EV2's
// automatedRetry.errorContainsAny can match on it and re-run the gating step.
type EV2InfraRetryableError struct {
	Cause error
}

func (e *EV2InfraRetryableError) Error() string {
	return fmt.Sprintf("%s: %s", EV2InfraRetryableMarker, e.Cause.Error())
}

func (e *EV2InfraRetryableError) Unwrap() error {
	return e.Cause
}

// abortTimeout bounds the best-effort abort issued when monitoring is cancelled.
// It must stay well within the process's shutdown grace period so the request can
// be sent before the container is killed.
const abortTimeout = 30 * time.Second

// Monitor handles job execution and monitoring
type Monitor struct {
	client               *Client
	pollInterval         time.Duration
	timeout              time.Duration
	notFoundGracePeriod  time.Duration
	dryRun               bool
	gatePromotion        bool
	allowEV2Retry        bool
	abortOnCancel        bool
	maxAutoRetryFailures int

	// checkRetryMarker fetches finished.json for a job's status URL and reports whether,
	// and why, the run is safe to auto-retry. Defaults to jobAllowsEV2Retry; overridable in
	// tests.
	checkRetryMarker func(ctx context.Context, jobURL string, maxAutoRetryFailures int) (RetryEligibility, error)
}

// DefaultNotFoundGracePeriod bounds how long waitForCompletion tolerates a consecutive run
// of 404s from GetJobStatus before giving up - long enough to ride out a short-lived Prow/
// OCP hiccup (e.g. an oauth-proxy restart or a brief maintenance window), but short enough
// that a job that's genuinely gone for good doesn't burn the whole --timeout budget. 30
// minutes is several multiples of the 300s default --poll-interval, so a real outage gets
// more than one chance to recover before this gives up.
const DefaultNotFoundGracePeriod = 30 * time.Minute

// MonitorConfig carries the settings a Monitor uses to poll a Prow job and, on caller
// cancellation, to abort it. It is a struct rather than a parameter list because the
// flags are all optional booleans and durations, and a named field keeps a caller from
// silently passing one in the wrong position.
type MonitorConfig struct {
	// PollInterval is how often the job status is polled. Must be greater than zero;
	// Validate() enforces that for the CLI paths.
	PollInterval time.Duration
	// Timeout bounds the whole monitoring window. Reaching it is reported as a timeout
	// and deliberately does not abort the Prow job, unlike a caller cancellation.
	Timeout time.Duration
	// NotFoundGracePeriod bounds how long a consecutive run of 404s from GetJobStatus
	// is tolerated before the monitor gives up on the job (see
	// DefaultNotFoundGracePeriod); pass that constant unless a caller wants to tune it.
	NotFoundGracePeriod time.Duration
	// DryRun logs the submission and returns without submitting the job.
	DryRun bool
	// GatePromotion makes a non-success job state a failure for the caller instead of
	// being ignored as an unexpected state.
	GatePromotion bool
	// AllowEV2Retry opts into checking a failed job's finished.json metadata and, if it
	// marks the failure as safe to retry (see AROSLSRE-1721), failing with
	// EV2RetryableError instead of a plain JobFailedError - so the EV2 gating step's
	// automatedRetry re-runs the whole step, rather than prow-job-executor resubmitting
	// the job itself. It has no effect unless GatePromotion is also set.
	AllowEV2Retry bool
	// AbortOnCancel aborts the running Prow job when the caller's context is
	// cancelled, e.g. EV2 sends SIGTERM because the rollout was cancelled. Off by
	// default: the Gangway bulk abort cannot target one execution, so a different
	// job of the same repository and type created in the same second can be
	// aborted as well.
	AbortOnCancel bool
	// MaxAutoRetryFailures caps how many failed tests a run may have (all labeled
	// allow-retry) and still qualify for the EV2 auto-retry; pass
	// DefaultMaxEV2AutoRetryFailures unless a caller wants to tune it without an ARO-HCP
	// rebuild.
	MaxAutoRetryFailures int
}

// NewMonitor creates a new job monitor from config.
func NewMonitor(client *Client, config MonitorConfig) *Monitor {
	return &Monitor{
		client:               client,
		pollInterval:         config.PollInterval,
		timeout:              config.Timeout,
		notFoundGracePeriod:  config.NotFoundGracePeriod,
		dryRun:               config.DryRun,
		gatePromotion:        config.GatePromotion,
		allowEV2Retry:        config.AllowEV2Retry,
		abortOnCancel:        config.AbortOnCancel,
		maxAutoRetryFailures: config.MaxAutoRetryFailures,
		checkRetryMarker:     jobAllowsEV2Retry,
	}
}

// JobOutcome carries the result of waiting for a Prow job, with retry eligibility as an
// explicit field rather than something callers have to infer by type-asserting Err. Only a
// job that completed in the "failure" state (as opposed to "error"/"aborted", which usually
// indicate an infra problem or a cancellation) is ever Retryable; ExecuteAndWait uses this
// field directly instead of errors.As-ing for *JobFailedError.
type JobOutcome struct {
	// Err is nil on success, otherwise the reason WaitForCompletion stopped waiting.
	Err error
	// Retryable is true only when Err is non-nil and came from the job finishing in the
	// "failure" state - the class of failure the EV2 auto-retry (AROSLSRE-1721) applies to.
	Retryable bool
	// JobURL is the Prow status page URL. It's only populated when Err is non-nil and
	// gating was requested (FailureState/ErrorState/AbortedState with m.gatePromotion set,
	// or a timeout after a status was observed) - it's empty on success and on the
	// non-gating "unexpected status" paths, since there's no failure to report there.
	JobURL string
}

// WaitForCompletion polls job status until completion. Cancellation of ctx is
// treated as a signal to abort the Prow job when abortOnCancel is set.
func (m *Monitor) WaitForCompletion(ctx context.Context, logger logr.Logger, prowExecutionID string) error {
	return m.waitForCompletion(ctx, logger, prowExecutionID).Err
}

// waitForCompletion is the shared polling implementation. It returns a JobOutcome so callers
// that need to distinguish a retry-eligible job failure (ExecuteAndWait) can check
// outcome.Retryable directly, without control flow via typed-error inspection.
func (m *Monitor) waitForCompletion(ctx context.Context, logger logr.Logger, prowExecutionID string) JobOutcome {
	// Bound monitoring by the configured timeout while keeping a handle on the
	// caller's context, so an external cancellation (e.g. EV2/ACI sending SIGTERM
	// when the rollout is cancelled) can be told apart from our own timeout.
	parent := ctx
	monCtx, cancel := context.WithTimeout(parent, m.timeout)
	defer cancel()

	// Create ticker for polling interval
	ticker := time.NewTicker(m.pollInterval)
	defer ticker.Stop()

	// notFoundSince tracks how long the current consecutive run of 404s from
	// GetJobStatus has lasted (zero means "not currently 404ing"). It's reset on any
	// successful status fetch, so a job that goes 404 -> recovers -> 404 again (e.g.
	// across two separate Prow/OCP hiccups) gets a fresh grace period each time, rather
	// than accumulating toward a single budget across unrelated outages.
	var notFoundSince time.Time

	// Check status immediately, then poll at intervals
	for {
		job, err := m.client.GetJobStatus(monCtx, prowExecutionID)
		// A fetch cut short by cancellation or by our own timeout is reported by the
		// select below, not as a status fetch failure, so it leaves both branches below
		// untouched and falls through to it.
		if err != nil && monCtx.Err() == nil {
			if IsNotFoundError(err) {
				if notFoundSince.IsZero() {
					notFoundSince = time.Now()
				}
				// A 404 that survived GetJobStatus's own propagation-delay retries could
				// still be a transient Prow/OCP hiccup (e.g. an oauth-proxy restart or a
				// brief maintenance window), so give it up to notFoundGracePeriod to
				// recover before concluding the job's status page will never appear
				// (e.g. it was garbage-collected) and giving up.
				if elapsed := time.Since(notFoundSince); elapsed >= m.notFoundGracePeriod {
					return JobOutcome{Err: fmt.Errorf("job %s not found for over %v: %w", prowExecutionID, m.notFoundGracePeriod, err)}
				}
				logger.Error(err, "Job status endpoint returned 404, still within grace period, will continue polling", "notFoundFor", time.Since(notFoundSince))
			} else {
				logger.Error(err, "Failed to get job status after retries, will continue polling")
			}
		} else if err == nil {
			notFoundSince = time.Time{}
			status := string(job.Status.State)
			// Derive a per-poll logger instead of re-wrapping logger, so repeated
			// polls don't stack duplicate key/value pairs onto every later line.
			jobLogger := logger.WithValues(
				"prowExecutionID", prowExecutionID,
				"status", status,
				"jobName", job.Spec.Job,
				"prowUrl", job.Status.URL,
			)
			jobLogger.Info("Job status update")

			switch status {
			case string(prowjobs.SuccessState):
				jobLogger.Info("Job completed successfully")
				return JobOutcome{}
			case string(prowjobs.FailureState):
				if m.gatePromotion {
					return JobOutcome{
						Err:       &JobFailedError{ProwExecutionID: prowExecutionID, JobURL: job.Status.URL},
						Retryable: true,
						JobURL:    job.Status.URL,
					}
				} else {
					jobLogger.Info("Unexpected job state, but gating is not requested.")
					return JobOutcome{}
				}
			case string(prowjobs.ErrorState):
				if m.gatePromotion {
					return JobOutcome{
						Err:    fmt.Errorf("job %s encountered an error - check Prow status page and job logs for details: %s", prowExecutionID, job.Status.URL),
						JobURL: job.Status.URL,
					}
				} else {
					jobLogger.Info("Unexpected job state, but gating is not requested.")
					return JobOutcome{}
				}
			case string(prowjobs.AbortedState):
				if m.gatePromotion {
					return JobOutcome{
						Err:    fmt.Errorf("job %s was aborted - this may be due to timeout or manual cancellation", prowExecutionID),
						JobURL: job.Status.URL,
					}
				} else {
					jobLogger.Info("Unexpected job state, but gating is not requested.")
					return JobOutcome{}
				}
			}
		}

		select {
		case <-monCtx.Done():
			// Distinguish caller cancellation (rollout cancelled) from the monitor's
			// own timeout and from a deadline on the parent: only an explicit
			// cancellation should abort the Prow job.
			if parent.Err() == context.Canceled {
				m.handleCancellation(parent, logger, prowExecutionID)
				return JobOutcome{Err: fmt.Errorf("job monitoring cancelled for job %s: %w", prowExecutionID, context.Cause(parent))}
			}
			if job != nil {
				return JobOutcome{
					Err:    fmt.Errorf("job monitoring timed out after %v - job %s may still be running, check Prow UI: %s", m.timeout, prowExecutionID, job.Status.URL),
					JobURL: job.Status.URL,
				}
			}
			return JobOutcome{Err: fmt.Errorf("job monitoring timed out after %v - job %s may still be running (unable to retrieve job status)", m.timeout, prowExecutionID)}
		case <-ticker.C:
			// Continue to next iteration
		}
	}
}

// handleCancellation makes a best-effort attempt to abort the Prow job after the
// monitoring context was cancelled by the caller (rollout cancellation). The
// abort runs on a fresh, short-lived context derived from the cancelled parent
// (values preserved, cancellation dropped) so the request can still be sent
// during the process's shutdown grace period.
func (m *Monitor) handleCancellation(parent context.Context, logger logr.Logger, prowExecutionID string) {
	if !m.abortOnCancel {
		logger.Info("Monitoring cancelled; abort-on-cancel disabled, leaving Prow job running", "prowExecutionID", prowExecutionID)
		return
	}

	logger.Info("Monitoring cancelled; handling Prow job abort", "prowExecutionID", prowExecutionID)
	// Derive a fresh, short-lived context (values preserved, cancellation dropped)
	// and re-attach the logger explicitly: the client methods extract it via
	// logr.FromContext, so the abort must not depend on the parent carrying one.
	abortCtx, cancel := context.WithTimeout(context.WithoutCancel(parent), abortTimeout)
	abortCtx = logr.NewContext(abortCtx, logger)
	defer cancel()

	if err := m.client.AbortJob(abortCtx, prowExecutionID); err != nil {
		logger.Error(err, "Failed to abort Prow job after cancellation", "prowExecutionID", prowExecutionID)
	}
}

// ExecuteAndWait submits a job once and waits for completion. It never resubmits the job
// itself. If the job's JobOutcome comes back Retryable (see JobOutcome) and this Monitor has
// allowEV2Retry set, it fetches the failed job's finished.json and, depending on what it
// finds, returns a distinct retryable error instead of the plain job-failure error:
// EV2RetryableError when only known-issue tests failed (AROSLSRE-1721), or
// EV2InfraRetryableError when no step ever ran the aro-hcp-tests suite at all (a pre-test
// infra failure, e.g. lease-acquire capacity exhaustion). The EV2 gating step's
// pipeline.yaml matches both markers via automatedRetry.errorContainsAny and re-runs the
// whole step from scratch - prow-job-executor only decides eligibility, EV2 owns the
// actual retry.
func (m *Monitor) ExecuteAndWait(ctx context.Context, logger logr.Logger, request *prowgangway.CreateJobExecutionRequest) error {
	// WaitForCompletion applies m.timeout itself; don't apply it again here too, since a
	// child context can't outlive its parent - doing so would start the whole monitoring
	// window early, before the job is even submitted.

	// Submit job
	logger.Info("Submitting Prow job", "jobName", request.JobName)
	if m.dryRun {
		logger.Info("Dry-run is set, exiting.")
		return nil
	}
	prowExecutionID, err := m.client.SubmitJob(ctx, request)
	if err != nil {
		return fmt.Errorf("failed to submit job: %w", err)
	}

	logger.Info("Job submitted successfully", "prowExecutionID", prowExecutionID, "jobName", request.JobName)

	outcome := m.waitForCompletion(ctx, logger, prowExecutionID)
	if outcome.Err == nil || !m.allowEV2Retry || !outcome.Retryable {
		return outcome.Err
	}

	eligibility, checkErr := m.checkRetryMarker(ctx, outcome.JobURL, m.maxAutoRetryFailures)
	if checkErr != nil {
		logger.Error(checkErr, "Failed to inspect finished.json for the EV2 retry signal, failing normally", "prowExecutionID", prowExecutionID)
		return outcome.Err
	}

	switch eligibility {
	case KnownIssueEligible:
		logger.Info("finished.json marks the run as safe to retry, failing with the EV2-retryable marker so the gating step's automatedRetry re-runs it", "prowExecutionID", prowExecutionID, "jobURL", outcome.JobURL)
		return &EV2RetryableError{Cause: outcome.Err}
	case InfraPreconditionEligible:
		logger.Info("no step ever ran the aro-hcp-tests suite - treating this as a pre-test infra failure safe to retry once, failing with the EV2 infra-retryable marker", "prowExecutionID", prowExecutionID, "jobURL", outcome.JobURL)
		return &EV2InfraRetryableError{Cause: outcome.Err}
	default:
		return outcome.Err
	}
}
