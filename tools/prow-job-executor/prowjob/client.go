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

// Package prowjob provides functionality for interacting with OpenShift Prow jobs,
// including job submission, status monitoring, and authentication via Azure Key Vault.
package prowjob

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"

	"k8s.io/apimachinery/pkg/util/wait"

	prowjobs "sigs.k8s.io/prow/pkg/apis/prowjobs/v1"
	prowgangway "sigs.k8s.io/prow/pkg/gangway"
	"sigs.k8s.io/yaml"

	"github.com/Azure/ARO-Tools/tools/prow-job-executor/internal/retry"
)

// bulkStatusChangePath is the Gangway REST route for BulkJobStatusChange; it
// shares the host of the executions endpoint.
const bulkStatusChangePath = "/v1/bulk-job-status-update"

// executionsPath is the Gangway REST route the executor is configured against
// (--gangway-url). It is used to derive the bulk route while preserving any
// base-path prefix the URL may carry.
const executionsPath = "/v1/executions"

// jobSubmissionResponse represents the minimal JSON response from Gangway API for job submission
type jobSubmissionResponse struct {
	ID string `json:"id"`
}

// Client handles Prow API interactions
type Client struct {
	token         string
	client        *http.Client
	gangwayURL    string
	bulkURL       string
	prowURL       string
	submitBackoff wait.Backoff
	statusBackoff wait.Backoff
}

// NewClient creates a new Prow API client with the provided authentication token and API URLs.
func NewClient(token, gangwayURL, prowURL string) *Client {
	return &Client{
		token:      token,
		gangwayURL: gangwayURL,
		bulkURL:    deriveBulkURL(gangwayURL),
		prowURL:    prowURL,
		client: &http.Client{
			Timeout: 30 * time.Second,
		},
		// Exponential backoff with jitter for transient job-submission failures.
		// Delays between attempts grow 1, 2, 4, 8, 16, 32 minutes over up to 7
		// attempts, for a worst-case cumulative wait of ~63 minutes before giving
		// up. The parent context still bounds the total runtime.
		//
		// Note: apimachinery's Backoff.Cap not only clamps an individual delay but
		// also stops all further retries once the cap is reached, so the schedule
		// is deliberately bounded by Steps rather than Cap.
		submitBackoff: wait.Backoff{
			Duration: time.Minute, // Initial delay
			Factor:   2.0,         // Exponential factor
			Jitter:   0.1,         // 10% jitter to de-sync concurrent submitters
			Steps:    7,           // Maximum attempts (~63m worst-case cumulative wait)
		},
		// Exponential backoff with jitter for transient GetJobStatus failures - a
		// freshly submitted job's status may 404 until it propagates, and transport
		// errors are transient. This only absorbs that short propagation delay; a 404
		// that outlives it is handled separately by waitForCompletion's
		// notFoundGracePeriod, which tolerates a longer outage (e.g. a Prow/OCP
		// maintenance window) across repeated polls.
		statusBackoff: wait.Backoff{
			Duration: time.Second,      // Initial delay
			Factor:   2.0,              // Exponential factor
			Jitter:   0.1,              // 10% jitter
			Steps:    3,                // Maximum attempts
			Cap:      10 * time.Second, // Maximum delay cap
		},
	}
}

// deriveBulkURL returns the Gangway bulk job status-change endpoint that shares
// the host of the executions endpoint. Any base-path prefix and any query parameter
// the deployment needs for routing or tenancy are preserved (e.g.
// https://host/gangway/v1/executions?tenant=ci yields
// https://host/gangway/v1/bulk-job-status-update?tenant=ci); the executions-list
// parameters job_name and status are dropped. Callers are expected to have
// already validated gangwayURL as an absolute http(s) URL (see
// validateHTTPURL in options.go's Validate()); NewClient has no error return,
// so if an invalid URL reaches here anyway, the input is returned unchanged as
// a defense-in-depth fallback rather than panicking - AbortJob still surfaces
// a clear HTTP error at request time.
func deriveBulkURL(gangwayURL string) string {
	u, err := url.Parse(gangwayURL)
	if err != nil {
		return gangwayURL
	}
	u.Path = strings.TrimSuffix(strings.TrimRight(u.Path, "/"), executionsPath) + bulkStatusChangePath
	// Keep query parameters the deployment needs for routing or tenancy, which the
	// submission and execution-list requests also carry. Only the executions-list
	// parameters are dropped, since they do not apply to this endpoint.
	query := u.Query()
	query.Del("job_name")
	query.Del("status")
	u.RawQuery = query.Encode()
	u.ForceQuery = false
	u.Fragment = ""
	return u.String()
}

// transient errors with exponential backoff.
//
// The Gangway API enforces a low request-rate limit (~9 requests/minute per client
// IP) and rejects excess requests immediately with HTTP 429 rather than queueing
// them. Without retries a momentary rate-limit fails the whole EV2 gating step,
// forcing the entire deployment job to be restarted. Only transient failures
// (HTTP 429, 5xx, and network errors) are retried; everything else fails fast.
func (c *Client) SubmitJob(ctx context.Context, request *prowgangway.CreateJobExecutionRequest) (string, error) {
	return retry.WithValue(ctx, c.submitBackoff, isRetryableError, func(ctx context.Context) (string, error) {
		return c.submitJobOnce(ctx, request)
	})
}

// submitJobOnce performs a single job submission request without retry logic.
func (c *Client) submitJobOnce(ctx context.Context, request *prowgangway.CreateJobExecutionRequest) (string, error) {
	logger, err := logr.FromContext(ctx)
	if err != nil {
		return "", err
	}

	data, err := json.Marshal(request)
	if err != nil {
		return "", fmt.Errorf("failed to marshal job request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, "POST", c.gangwayURL, bytes.NewBuffer(data))
	if err != nil {
		return "", fmt.Errorf("failed to create HTTP request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("failed to submit job: %w", err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			logger.Error(err, "failed to close body")
		}
	}()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		err := fmt.Errorf("job submission failed with status %d: %s", resp.StatusCode, string(body))
		return "", &httpStatusError{statusCode: resp.StatusCode, err: err}
	}

	var response jobSubmissionResponse
	if err := json.NewDecoder(resp.Body).Decode(&response); err != nil {
		return "", fmt.Errorf("failed to decode job response: %w", err)
	}

	return response.ID, nil
}

// GetJobStatus retrieves the full job information by Prow execution ID with retry logic
func (c *Client) GetJobStatus(ctx context.Context, prowExecutionID string) (*prowjobs.ProwJob, error) {
	// Everything except a non-retryable HTTP status (e.g. 401/403) is retried: a
	// freshly submitted job's status may 404 until it propagates, and transport
	// errors are transient.
	isRetryable := func(err error) bool {
		return !isNonRetryableHTTPError(err)
	}

	return retry.WithValue(ctx, c.statusBackoff, isRetryable, func(ctx context.Context) (*prowjobs.ProwJob, error) {
		return c.getJobStatusOnce(ctx, prowExecutionID)
	})
}

// getJobStatusOnce performs a single job status request without retry logic
func (c *Client) getJobStatusOnce(ctx context.Context, prowExecutionID string) (*prowjobs.ProwJob, error) {
	logger, err := logr.FromContext(ctx)
	if err != nil {
		return nil, err
	}

	statusURL, err := url.Parse(c.prowURL)
	if err != nil {
		return nil, fmt.Errorf("failed to parse prow URL %q: %w", c.prowURL, err)
	}
	query := statusURL.Query()
	query.Set("prowjob", prowExecutionID)
	statusURL.RawQuery = query.Encode()

	req, err := http.NewRequestWithContext(ctx, "GET", statusURL.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create HTTP request: %w", err)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to get job status: %w", err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			logger.Error(err, "failed to close body")
		}
	}()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		err := fmt.Errorf("failed to get job status, status code: %d, body: %s", resp.StatusCode, string(body))
		return nil, &httpStatusError{statusCode: resp.StatusCode, err: err}
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}

	var prowJob prowjobs.ProwJob
	if err := yaml.Unmarshal(body, &prowJob); err != nil {
		bodyStr := fmt.Sprintf("%.1000s", string(body))
		return nil, fmt.Errorf("failed to decode job status as YAML: %w, response body: %s", err, bodyStr)
	}

	return &prowJob, nil
}

// ev2RolloutRegionAnnotation is the ProwJob annotation carrying the EV2 rollout
// region. It mirrors the key set by the executor when submitting the job and is
// used here only for logging, since the Gangway abort API cannot filter on it.
const ev2RolloutRegionAnnotation = "ev2.rollout/region"

// abortWindowSettleTime is how long the target must have existed before the abort is
// attempted. Gangway stamps StartTime when it constructs the ProwJob, before the object
// is persisted, and every replica stamps from its own clock, so an execution whose
// StartTime falls in the target's second can still become visible after the isolation
// check. The margin keeps such an in-flight creation out of the window in practice. It
// is a timing margin, not a proof that the window is closed.
const abortWindowSettleTime = time.Second + 5*time.Second

// AbortJob requests cancellation of a running Prow job identified by its
// execution ID.
//
// The Gangway API exposes no per-execution abort. The only available mechanism
// is BulkJobStatusChange, which selects jobs by type, refs (org/repo), state and
// a StartTime window; it cannot target an execution ID, and it cannot filter by
// job name or region. ProwJob StartTime is the creation time, serialized at
// one-second precision, so a [StartTime, StartTime] window matches every job of
// that type and repository that was created in the same second. One EV2 pipeline
// fans a rollout out to several regions, and one merge can start several
// postsubmit jobs of the same repository, so the selector can match more than the
// intended execution.
//
// AbortJob therefore bounds the window before sending the request: it enumerates
// every execution of the target's job name in any state and skips the abort unless
// the target is present and no execution the selector could match shares its
// creation second. StartTime never changes after creation and a terminal job never
// returns to pending, so an execution stamped in another second cannot enter the
// window later. The target itself has to appear in the enumeration, because a check
// that does not account for the target bounds nothing.
//
// Two cases stay heuristic rather than proven. An execution stamped in the target's
// second but persisted afterwards is missing from the enumeration; abortWindowSettleTime
// waits for such a creation to surface, but no margin proves it has. And the selector
// cannot filter by job name, so a differently named job of the same repository and
// type is outside the enumeration entirely. Both are why callers opt in rather than
// enabling the abort by default.
//
// Aborting is best-effort and idempotent: a terminal job is a no-op, a job with
// no recorded StartTime is skipped, and an un-isolable job is skipped.
func (c *Client) AbortJob(ctx context.Context, prowExecutionID string) error {
	logger, err := logr.FromContext(ctx)
	if err != nil {
		return err
	}

	job, err := c.GetJobStatus(ctx, prowExecutionID)
	if err != nil {
		return fmt.Errorf("failed to look up job %s before aborting: %w", prowExecutionID, err)
	}

	state := job.Status.State
	region := job.Annotations[ev2RolloutRegionAnnotation]
	logger = logger.WithValues("prowExecutionID", prowExecutionID, "jobName", job.Spec.Job, "status", string(state), "region", region)

	if isTerminalState(state) {
		logger.Info("Job already in a terminal state, nothing to abort")
		return nil
	}

	if job.Status.StartTime.IsZero() {
		// Without a recorded StartTime the bulk selector cannot be bounded at all,
		// so we refuse to issue an abort that could cancel sibling jobs sharing the
		// same type and refs.
		logger.Info("Job has no recorded start time yet; skipping abort to avoid affecting other jobs")
		return nil
	}

	// A [StartTime, StartTime] window also matches executions stamped in the same second
	// but persisted after the isolation check below. Wait a margin so such an in-flight
	// creation is very likely visible first; abortWindowSettleTime explains why this is a
	// heuristic rather than a guarantee.
	if age := time.Since(job.Status.StartTime.Time); age < abortWindowSettleTime {
		logger.Info("Job is too recent for the abort window to have settled; skipping abort", "age", age)
		return nil
	}

	// The bulk selector only carries a job-type label for presubmit, postsubmit and
	// periodic jobs. Batch and unknown types translate to a type Gangway drops, which
	// would match every job type in the same refs/state/window.
	jobType := prowgangway.TranslateProwJobType(job.Spec.Type)
	switch jobType {
	case prowgangway.JobExecutionType_PRESUBMIT, prowgangway.JobExecutionType_POSTSUBMIT, prowgangway.JobExecutionType_PERIODIC:
	default:
		logger.Info("Job type has no bulk selector label; skipping abort to avoid selecting unrelated jobs", "jobType", jobType.String())
		return nil
	}

	if job.Spec.Refs == nil {
		// refs (org/repo) are part of the bulk selector and the API cannot filter
		// by job name; aborting with nil refs could match a much broader set of
		// jobs sharing only type/state. Refuse rather than risk over-selecting.
		// Checked before the isolation probe below so we skip its extra HTTP calls
		// during shutdown when we would refuse to abort anyway.
		logger.Info("Job has no refs; skipping abort to avoid selecting unrelated jobs")
		return nil
	}
	if job.Spec.Cluster == "" {
		// The cluster is part of the bulk selector. An empty value sends no cluster
		// constraint, which would match jobs of the same type and repository on every
		// build cluster in the same start second.
		logger.Info("Job has no recorded cluster; skipping abort to avoid selecting jobs on other clusters")
		return nil
	}
	if job.Spec.Refs.Org == "" || job.Spec.Refs.Repo == "" {
		// Gangway drops a refs label whose value is empty, so a partial refs object
		// would match every repository sharing the type, state and window.
		logger.Info("Job refs are incomplete; skipping abort to avoid selecting unrelated jobs", "org", job.Spec.Refs.Org, "repo", job.Spec.Refs.Repo)
		return nil
	}
	refs, err := prowgangway.FromCrdRefs(job.Spec.Refs)
	if err != nil {
		return fmt.Errorf("failed to convert refs for job %s: %w", prowExecutionID, err)
	}

	// Isolation check: the bulk API is region-blind, job-name-blind and
	// second-precise, so aborting when another execution could share the window
	// would cancel that execution too.
	isolated, err := c.abortWindowIsIsolated(ctx, logger, job, prowExecutionID)
	if err != nil {
		// If we cannot prove isolation we err on the side of caution and leave the
		// job running rather than risk cancelling another execution.
		logger.Error(err, "Could not verify the abort would be isolated to this execution; skipping abort")
		return nil
	}
	if !isolated {
		return nil
	}

	// Pin the window to the StartTime, truncated to seconds so it matches the
	// same second-precision window the isolation check uses (and the precision at
	// which ProwJob StartTime is serialized). isMatchingCondition treats the
	// bounds inclusively, so [StartTime, StartTime] is the tightest window the
	// API allows.
	start := timestamppb.New(job.Status.StartTime.Truncate(time.Second))
	request := &prowgangway.BulkJobStatusChangeRequest{
		JobStatusChange: &prowgangway.JobStatusChange{
			Current: prowgangway.TranslateProwJobStatus(&job.Status),
			Desired: prowgangway.JobExecutionStatus_ABORTED,
		},
		JobType:       jobType,
		Cluster:       job.Spec.Cluster,
		Refs:          refs,
		StartedAfter:  start,
		StartedBefore: start,
	}

	logger.Info("Requesting abort of Prow job")
	if err := c.postBulkStatusChange(ctx, request); err != nil {
		return fmt.Errorf("failed to abort job %s: %w", prowExecutionID, err)
	}
	logger.Info("Abort request sent for Prow job")
	return nil
}

// abortWindowIsIsolated reports whether the target job is the only execution the
// bulk selector could match in its one-second StartTime window. Executions are
// enumerated in every state, because a sibling that is still queued shares the
// creation-second StartTime and can become pending while Gangway processes the
// request asynchronously. It returns false (with a clear log) when a sibling could
// fall into the window, and an error when isolation cannot be proven, so the
// caller can skip the abort instead of cancelling another job.
func (c *Client) abortWindowIsIsolated(ctx context.Context, logger logr.Logger, job *prowjobs.ProwJob, prowExecutionID string) (bool, error) {
	targetSecond := job.Status.StartTime.Truncate(time.Second)
	targetType := prowgangway.TranslateProwJobType(job.Spec.Type)

	executions, err := c.ListExecutions(ctx, job.Spec.Job, prowgangway.JobExecutionStatus_JOB_EXECUTION_STATUS_UNSPECIFIED)
	if err != nil {
		return false, fmt.Errorf("failed to list concurrent executions of job %q: %w", job.Spec.Job, err)
	}

	targetListed := false
	for _, exec := range executions {
		siblingID := exec.GetId()
		if siblingID == prowExecutionID {
			targetListed = true
			continue
		}
		// The job type is part of the bulk selector, and the list already reports it.
		if exec.GetJobType() != targetType {
			continue
		}
		// A terminal execution cannot return to the pending state the bulk update
		// selects on, so it cannot be cancelled by this request.
		if isTerminalExecutionStatus(exec.GetJobStatus()) {
			continue
		}
		if siblingID == "" {
			// A non-terminal entry we cannot identify can neither be inspected nor
			// compared, so the window is unprovable rather than empty of siblings.
			return false, fmt.Errorf("execution list for job %q contains a non-terminal entry without an ID, so the abort window cannot be bounded", job.Spec.Job)
		}

		sibling, err := c.GetJobStatus(ctx, siblingID)
		if err != nil {
			// We could not inspect a concurrent execution, so we cannot rule out a
			// shared window; treat that as un-isolable.
			return false, fmt.Errorf("failed to inspect concurrent execution %s: %w", siblingID, err)
		}
		if sibling.Spec.Cluster != job.Spec.Cluster {
			continue
		}
		if !sameBulkSelectorRefs(sibling.Spec.Refs, job.Spec.Refs) {
			continue
		}
		if sibling.Status.StartTime.IsZero() {
			// Without a StartTime the execution cannot be placed relative to the
			// window, so isolation is unprovable rather than assumed.
			return false, fmt.Errorf("concurrent execution %s has no start time, so the abort window cannot be bounded", siblingID)
		}
		if sibling.Status.StartTime.Truncate(time.Second).Equal(targetSecond) {
			logger.Info("Skipping abort: a concurrent execution shares the abort window and cannot be isolated; leaving the Prow job running",
				"conflictingExecutionID", siblingID,
				"conflictingRegion", sibling.Annotations[ev2RolloutRegionAnnotation],
				"conflictingStatus", string(sibling.Status.State),
				"startWindow", targetSecond.UTC().Format(time.RFC3339))
			return false, nil
		}
	}

	// Gangway lists executions by the prow.k8s.io/job label. A list that does not
	// contain the target cannot prove anything about the window, so skip instead of
	// sending a request broader than the evidence.
	if !targetListed {
		return false, fmt.Errorf("execution %s is missing from the execution list for job %q, so the abort window cannot be bounded", prowExecutionID, job.Spec.Job)
	}

	return true, nil
}

// isTerminalExecutionStatus reports whether a Gangway job execution status is final
// and therefore cannot return to the pending state the bulk abort selects on.
func isTerminalExecutionStatus(status prowgangway.JobExecutionStatus) bool {
	switch status {
	case prowgangway.JobExecutionStatus_SUCCESS,
		prowgangway.JobExecutionStatus_FAILURE,
		prowgangway.JobExecutionStatus_ABORTED,
		prowgangway.JobExecutionStatus_ERROR:
		return true
	default:
		return false
	}
}

// sameBulkSelectorRefs reports whether two sets of refs match the org/repo part of
// the bulk selector, so an execution of a different repository is not treated as a
// collision.
func sameBulkSelectorRefs(a, b *prowjobs.Refs) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Org == b.Org && a.Repo == b.Repo
}

// listExecutionsBackoff bounds retries for ListExecutions. It is deliberately
// shorter than GetJobStatus's backoff: ListExecutions sits on the AbortJob path,
// which runs within the short abortTimeout budget during process shutdown, so a
// single transient failure should not be allowed to eat into that budget and
// starve the abort of the time it needs to complete.
var listExecutionsBackoff = wait.Backoff{
	Duration: 500 * time.Millisecond,
	Factor:   2.0,
	Jitter:   0.1,
	Steps:    2,
	Cap:      2 * time.Second,
}

// ListExecutions returns the executions of the given job name filtered to the
// provided status, via the Gangway ListJobExecutions endpoint.
//
// Only transient failures (network errors, HTTP 429 and 5xx) are retried: a
// deterministic 4xx would otherwise consume the shutdown abort budget before the
// fail-safe skip. Retrying a couple of times avoids losing the abort to a one-off
// blip while staying well within that budget.
func (c *Client) ListExecutions(ctx context.Context, jobName string, status prowgangway.JobExecutionStatus) ([]*prowgangway.JobExecution, error) {
	return retry.WithValue(ctx, listExecutionsBackoff, isRetryableError, func(ctx context.Context) ([]*prowgangway.JobExecution, error) {
		return c.listExecutionsOnce(ctx, jobName, status)
	})
}

// listExecutionsOnce performs a single ListExecutions request without retry logic.
func (c *Client) listExecutionsOnce(ctx context.Context, jobName string, status prowgangway.JobExecutionStatus) ([]*prowgangway.JobExecution, error) {
	logger, err := logr.FromContext(ctx)
	if err != nil {
		return nil, err
	}

	u, err := url.Parse(c.gangwayURL)
	if err != nil {
		return nil, fmt.Errorf("failed to parse gangway URL %q: %w", c.gangwayURL, err)
	}
	// Keep any query already configured on the URL (e.g. a routing or tenant
	// parameter) and merge the list parameters into it.
	query := u.Query()
	query.Set("job_name", jobName)
	if status == prowgangway.JobExecutionStatus_JOB_EXECUTION_STATUS_UNSPECIFIED {
		// The caller asked for every state; a status inherited from the configured URL
		// would narrow the isolation scan without saying so.
		query.Del("status")
	} else {
		query.Set("status", status.String())
	}
	u.RawQuery = query.Encode()
	requestURL := u.String()

	req, err := http.NewRequestWithContext(ctx, "GET", requestURL, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create HTTP request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to list executions: %w", err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			logger.Error(err, "failed to close body")
		}
	}()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, &httpStatusError{statusCode: resp.StatusCode, err: fmt.Errorf("list executions failed with status %d: %s", resp.StatusCode, string(body))}
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}

	var executions prowgangway.JobExecutions
	if err := protojson.Unmarshal(body, &executions); err != nil {
		return nil, fmt.Errorf("failed to decode executions list: %w", err)
	}
	return executions.GetJobExecution(), nil
}

// isTerminalState reports whether a ProwJob state is final and therefore not
// abortable.
func isTerminalState(state prowjobs.ProwJobState) bool {
	switch state {
	case prowjobs.SuccessState, prowjobs.FailureState, prowjobs.AbortedState, prowjobs.ErrorState:
		return true
	default:
		return false
	}
}

// postBulkStatusChange POSTs a BulkJobStatusChangeRequest to Gangway, retrying on
// transient errors with a short exponential backoff that fits inside the abort budget.
func (c *Client) postBulkStatusChange(ctx context.Context, request *prowgangway.BulkJobStatusChangeRequest) error {
	// protojson is required here: the Gangway REST gateway expects proto3 JSON,
	// where enums are strings and Timestamps are RFC 3339 strings. Plain
	// encoding/json would emit integer enums and {seconds,nanos} timestamps that
	// the gateway rejects.
	data, err := protojson.Marshal(request)
	if err != nil {
		return fmt.Errorf("failed to marshal bulk status change request: %w", err)
	}

	backoff := wait.Backoff{
		Duration: time.Second,
		Factor:   2.0,
		Jitter:   0.1,
		Steps:    3,
		Cap:      10 * time.Second,
	}

	_, err = retry.WithValue(ctx, backoff, isRetryableError, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, c.postBulkStatusChangeOnce(ctx, data)
	})
	if err != nil {
		return fmt.Errorf("bulk status change failed: %w", err)
	}
	return nil
}

// postBulkStatusChangeOnce performs a single bulk status-change request without
// retry logic.
func (c *Client) postBulkStatusChangeOnce(ctx context.Context, data []byte) error {
	logger, err := logr.FromContext(ctx)
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, "POST", c.bulkURL, bytes.NewBuffer(data))
	if err != nil {
		return fmt.Errorf("failed to create HTTP request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to send bulk status change: %w", err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			logger.Error(err, "failed to close body")
		}
	}()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		err := fmt.Errorf("bulk status change failed with status %d: %s", resp.StatusCode, string(body))
		return &httpStatusError{statusCode: resp.StatusCode, err: err}
	}
	return nil
}

// httpStatusError wraps errors with HTTP status code information
type httpStatusError struct {
	statusCode int
	err        error
}

func (e *httpStatusError) Error() string {
	return e.err.Error()
}

func (e *httpStatusError) Unwrap() error {
	return e.err
}

// isNonRetryableHTTPError checks if an error represents a non-retryable HTTP status
func isNonRetryableHTTPError(err error) bool {
	var httpErr *httpStatusError
	if errors.As(err, &httpErr) {
		return !isRetryableStatusCode(httpErr.statusCode)
	}
	return false
}

// IsNotFoundError reports whether err is a GetJobStatus failure carrying an HTTP 404 -
// i.e. Prow's status endpoint has no record of the job at all, rather than a transient
// or auth failure. A freshly submitted job can 404 briefly before it propagates (which
// GetJobStatus's own retry already absorbs), but a 404 that survives those retries means
// the job's status page will never appear (e.g. it was garbage-collected), so callers
// should treat it as a definitive failure rather than keep polling until the overall
// timeout.
func IsNotFoundError(err error) bool {
	var httpErr *httpStatusError
	return errors.As(err, &httpErr) && httpErr.statusCode == http.StatusNotFound
}

// isRetryableError reports whether a job-submission error is transient and worth
// retrying. Only HTTP 429, 5xx responses and network-level errors are retried;
// deterministic failures (request marshaling/construction, response decoding, and
// other 4xx such as 400/404/409) are treated as permanent and fail fast.
func isRetryableError(err error) bool {
	var httpErr *httpStatusError
	if errors.As(err, &httpErr) {
		code := httpErr.statusCode
		return code == http.StatusTooManyRequests || (code >= 500 && code <= 599)
	}

	// Transport/network errors (timeouts, connection resets, etc.) are transient.
	var netErr net.Error
	return errors.As(err, &netErr)
}

// isRetryableStatusCode determines if an HTTP status code should be retried
func isRetryableStatusCode(statusCode int) bool {
	switch statusCode {
	case http.StatusUnauthorized, // 401
		http.StatusForbidden: // 403
		return false
	default:
		return true
	}
}
