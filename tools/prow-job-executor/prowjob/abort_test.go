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
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"google.golang.org/protobuf/encoding/protojson"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	prowjobs "sigs.k8s.io/prow/pkg/apis/prowjobs/v1"
	prowgangway "sigs.k8s.io/prow/pkg/gangway"
	"sigs.k8s.io/prow/pkg/kube"
	"sigs.k8s.io/yaml"
)

const testJobName = "branch-ci-Azure-ARO-HCP-main-e2e-integration-e2e-parallel"

// abortFixture is a test Prow/Gangway server. It serves ProwJob status (the Deck
// "?prowjob=<id>" endpoint), the Gangway ListJobExecutions endpoint
// ("?job_name=<>&status=<>"), and records any bulk status-change (abort) requests.
type abortFixture struct {
	srv       *httptest.Server
	jobs      map[string]*prowjobs.ProwJob
	bulkCount int32
	mu        sync.Mutex
	lastBulk  *prowgangway.BulkJobStatusChangeRequest

	// failListExecutions, when > 0, makes that many consecutive job_name (list
	// executions) requests fail with a transient 503 before responding normally.
	// Used to exercise ListExecutions' retry behavior.
	failListExecutions int32

	// emptyExecutionList makes ListJobExecutions answer with no executions, which
	// simulates a label lookup that does not return the target.
	emptyExecutionList atomic.Bool

	// anonymousExecution appends a non-terminal list entry without an execution ID.
	anonymousExecution atomic.Bool

	// requireTenant makes ListJobExecutions reject requests that do not carry the
	// tenant=ci query parameter, like a URL-scoped Gangway deployment.
	requireTenant atomic.Bool

	// listRequests counts ListJobExecutions requests, which makes retry behavior
	// observable.
	listRequests int32

	// listStatus, when non-zero, is the HTTP status ListJobExecutions answers with.
	listStatus int32
}

func newAbortFixture(t *testing.T, jobs map[string]*prowjobs.ProwJob) *abortFixture {
	t.Helper()
	f := &abortFixture{jobs: jobs}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == bulkStatusChangePath {
			atomic.AddInt32(&f.bulkCount, 1)
			raw, _ := io.ReadAll(r.Body)
			var parsed prowgangway.BulkJobStatusChangeRequest
			if err := protojson.Unmarshal(raw, &parsed); err == nil {
				f.mu.Lock()
				f.lastBulk = &parsed
				f.mu.Unlock()
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("{}"))
			return
		}

		q := r.URL.Query()
		if id := q.Get("prowjob"); id != "" {
			job, ok := f.jobs[id]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			body, err := yaml.Marshal(job)
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(body)
			return
		}

		if jobName := q.Get("job_name"); jobName != "" {
			atomic.AddInt32(&f.listRequests, 1)
			if code := atomic.LoadInt32(&f.listStatus); code != 0 {
				w.WriteHeader(int(code))
				return
			}
			if f.requireTenant.Load() && q.Get("tenant") != "ci" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte("missing tenant query parameter"))
				return
			}
			if atomic.AddInt32(&f.failListExecutions, -1) >= 0 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte("simulated transient failure"))
				return
			}

			var want prowgangway.JobExecutionStatus
			if name := q.Get("status"); name != "" {
				want = prowgangway.JobExecutionStatus(prowgangway.JobExecutionStatus_value[name])
			}
			execs := &prowgangway.JobExecutions{}
			if !f.emptyExecutionList.Load() {
				for id, j := range f.jobs {
					if j.Labels[kube.ProwJobAnnotation] != jobName {
						continue
					}
					st := prowgangway.TranslateProwJobStatus(&j.Status)
					if want != prowgangway.JobExecutionStatus_JOB_EXECUTION_STATUS_UNSPECIFIED && st != want {
						continue
					}
					execs.JobExecution = append(execs.JobExecution, &prowgangway.JobExecution{
						Id:        id,
						JobName:   j.Spec.Job,
						JobStatus: st,
						JobType:   prowgangway.TranslateProwJobType(j.Spec.Type),
					})
				}
			}
			if f.anonymousExecution.Load() {
				execs.JobExecution = append(execs.JobExecution, &prowgangway.JobExecution{
					JobName:   jobName,
					JobStatus: prowgangway.JobExecutionStatus_PENDING,
					JobType:   prowgangway.JobExecutionType_POSTSUBMIT,
				})
			}
			out, err := protojson.Marshal(execs)
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(out)
			return
		}

		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *abortFixture) client() *Client {
	return NewClient("test-token", f.srv.URL, f.srv.URL)
}

func (f *abortFixture) bulkRequests() int32 {
	return atomic.LoadInt32(&f.bulkCount)
}

func testJob(state prowjobs.ProwJobState, jobType prowjobs.ProwJobType, refs *prowjobs.Refs, start time.Time, region string) *prowjobs.ProwJob {
	pj := &prowjobs.ProwJob{
		ObjectMeta: metav1.ObjectMeta{
			Labels: map[string]string{kube.ProwJobAnnotation: testJobName},
		},
		Spec: prowjobs.ProwJobSpec{
			Job:     testJobName,
			Type:    jobType,
			Cluster: "test-cluster",
			Refs:    refs,
		},
		Status: prowjobs.ProwJobStatus{
			State: state,
			URL:   "https://prow.ci.openshift.org/view/job",
		},
	}
	if refs != nil {
		pj.Labels[kube.OrgLabel] = refs.Org
		pj.Labels[kube.RepoLabel] = refs.Repo
	}
	if region != "" {
		pj.Annotations = map[string]string{ev2RolloutRegionAnnotation: region}
	}
	if !start.IsZero() {
		pj.Status.StartTime = metav1.NewTime(start)
	}
	return pj
}

// settledStart returns a ProwJob creation time old enough for AbortJob to treat the
// creation second as closed to executions created later.
func settledStart() time.Time {
	return time.Now().Add(-time.Minute).Truncate(time.Second)
}

func postsubmitRefs() *prowjobs.Refs {
	return &prowjobs.Refs{Org: "Azure", Repo: "ARO-HCP", BaseRef: "main", BaseSHA: "deadbeef"}
}

func TestDeriveBulkURL(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "executions endpoint",
			in:   "https://gangway-ci.example.com/v1/executions",
			want: "https://gangway-ci.example.com/v1/bulk-job-status-update",
		},
		{
			name: "preserves routing query parameters",
			in:   "https://gangway-ci.example.com/v1/executions?tenant=ci",
			want: "https://gangway-ci.example.com/v1/bulk-job-status-update?tenant=ci",
		},
		{
			name: "drops executions-list query parameters",
			in:   "https://gangway-ci.example.com/v1/executions?tenant=ci&job_name=x&status=PENDING",
			want: "https://gangway-ci.example.com/v1/bulk-job-status-update?tenant=ci",
		},
		{
			name: "host only",
			in:   "http://127.0.0.1:8080",
			want: "http://127.0.0.1:8080/v1/bulk-job-status-update",
		},
		{
			name: "preserves base-path prefix",
			in:   "https://gangway-ci.example.com/gangway/v1/executions",
			want: "https://gangway-ci.example.com/gangway/v1/bulk-job-status-update",
		},
		{
			name: "trailing slash on executions",
			in:   "https://gangway-ci.example.com/v1/executions/",
			want: "https://gangway-ci.example.com/v1/bulk-job-status-update",
		},
		{
			name: "multiple trailing slashes on executions",
			in:   "https://gangway-ci.example.com/v1/executions//",
			want: "https://gangway-ci.example.com/v1/bulk-job-status-update",
		},
		{
			name: "bare trailing question mark",
			in:   "https://gangway-ci.example.com/v1/executions?",
			want: "https://gangway-ci.example.com/v1/bulk-job-status-update",
		},
		{
			name: "strips fragment",
			in:   "https://gangway-ci.example.com/v1/executions#frag",
			want: "https://gangway-ci.example.com/v1/bulk-job-status-update",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := deriveBulkURL(tc.in); got != tc.want {
				t.Fatalf("deriveBulkURL(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestIsTerminalState(t *testing.T) {
	terminal := []prowjobs.ProwJobState{
		prowjobs.SuccessState, prowjobs.FailureState, prowjobs.AbortedState, prowjobs.ErrorState,
	}
	for _, s := range terminal {
		if !isTerminalState(s) {
			t.Errorf("isTerminalState(%q) = false, want true", s)
		}
	}
	nonTerminal := []prowjobs.ProwJobState{
		prowjobs.TriggeredState, prowjobs.PendingState, prowjobs.SchedulingState,
	}
	for _, s := range nonTerminal {
		if isTerminalState(s) {
			t.Errorf("isTerminalState(%q) = true, want false", s)
		}
	}
}

func TestAbortJobRunningJob(t *testing.T) {
	start := settledStart()
	f := newAbortFixture(t, map[string]*prowjobs.ProwJob{
		"job-exec-123": testJob(prowjobs.PendingState, prowjobs.PostsubmitJob, postsubmitRefs(), start, "eastus"),
	})

	if err := f.client().AbortJob(testContext(), "job-exec-123"); err != nil {
		t.Fatalf("AbortJob returned error: %v", err)
	}

	if got := f.bulkRequests(); got != 1 {
		t.Fatalf("expected exactly 1 bulk request, got %d", got)
	}

	f.mu.Lock()
	req := f.lastBulk
	f.mu.Unlock()
	if req == nil {
		t.Fatal("bulk request body was not captured")
	}
	if req.GetJobStatusChange().GetCurrent() != prowgangway.JobExecutionStatus_PENDING {
		t.Errorf("current = %v, want PENDING", req.GetJobStatusChange().GetCurrent())
	}
	if req.GetJobStatusChange().GetDesired() != prowgangway.JobExecutionStatus_ABORTED {
		t.Errorf("desired = %v, want ABORTED", req.GetJobStatusChange().GetDesired())
	}
	if req.GetJobType() != prowgangway.JobExecutionType_POSTSUBMIT {
		t.Errorf("jobType = %v, want POSTSUBMIT", req.GetJobType())
	}
	if req.GetCluster() != "test-cluster" {
		t.Errorf("cluster = %q, want test-cluster", req.GetCluster())
	}
	if req.GetRefs().GetOrg() != "Azure" || req.GetRefs().GetRepo() != "ARO-HCP" {
		t.Errorf("refs = %v, want org=Azure repo=ARO-HCP", req.GetRefs())
	}
	if !req.GetStartedAfter().AsTime().Equal(start) || !req.GetStartedBefore().AsTime().Equal(start) {
		t.Errorf("window = [%v, %v], want both = %v", req.GetStartedAfter().AsTime(), req.GetStartedBefore().AsTime(), start)
	}
}

// TestAbortJobRetriesTransientListExecutionsFailure verifies that a single
// transient failure of the Gangway ListJobExecutions endpoint (used by the
// isolation check) does not cause AbortJob to give up: ListExecutions retries
// with a short backoff, so the abort still goes through.
func TestAbortJobRetriesTransientListExecutionsFailure(t *testing.T) {
	start := settledStart()
	f := newAbortFixture(t, map[string]*prowjobs.ProwJob{
		"job-exec-123": testJob(prowjobs.PendingState, prowjobs.PostsubmitJob, postsubmitRefs(), start, "eastus"),
	})
	atomic.StoreInt32(&f.failListExecutions, 1)

	if err := f.client().AbortJob(testContext(), "job-exec-123"); err != nil {
		t.Fatalf("AbortJob returned error: %v", err)
	}
	if got := f.bulkRequests(); got != 1 {
		t.Fatalf("expected exactly 1 bulk request despite the transient ListExecutions failure, got %d", got)
	}
}

// TestAbortJobTruncatesWindowToSeconds verifies that a StartTime carrying
// sub-second nanoseconds is truncated to the second before pinning the bulk
// window, so the request matches the same second-precision window used by the
// isolation check and by Gangway's serialized StartTime.
func TestAbortJobTruncatesWindowToSeconds(t *testing.T) {
	second := settledStart()
	subSecond := second.Add(123456789 * time.Nanosecond)
	f := newAbortFixture(t, map[string]*prowjobs.ProwJob{
		"job-exec-123": testJob(prowjobs.PendingState, prowjobs.PostsubmitJob, postsubmitRefs(), subSecond, "eastus"),
	})

	if err := f.client().AbortJob(testContext(), "job-exec-123"); err != nil {
		t.Fatalf("AbortJob returned error: %v", err)
	}
	if got := f.bulkRequests(); got != 1 {
		t.Fatalf("expected exactly 1 bulk request, got %d", got)
	}

	f.mu.Lock()
	req := f.lastBulk
	f.mu.Unlock()
	if req == nil {
		t.Fatal("bulk request body was not captured")
	}
	if !req.GetStartedAfter().AsTime().Equal(second) || !req.GetStartedBefore().AsTime().Equal(second) {
		t.Errorf("window = [%v, %v], want both truncated to %v", req.GetStartedAfter().AsTime(), req.GetStartedBefore().AsTime(), second)
	}
}

func TestAbortJobTerminalIsNoop(t *testing.T) {
	start := settledStart()
	f := newAbortFixture(t, map[string]*prowjobs.ProwJob{
		"job-exec-123": testJob(prowjobs.SuccessState, prowjobs.PostsubmitJob, postsubmitRefs(), start, "eastus"),
	})

	if err := f.client().AbortJob(testContext(), "job-exec-123"); err != nil {
		t.Fatalf("AbortJob returned error: %v", err)
	}
	if got := f.bulkRequests(); got != 0 {
		t.Fatalf("expected no bulk request for terminal job, got %d", got)
	}
}

func TestAbortJobNoStartTimeIsNoop(t *testing.T) {
	f := newAbortFixture(t, map[string]*prowjobs.ProwJob{
		"job-exec-123": testJob(prowjobs.TriggeredState, prowjobs.PostsubmitJob, postsubmitRefs(), time.Time{}, "eastus"),
	})

	if err := f.client().AbortJob(testContext(), "job-exec-123"); err != nil {
		t.Fatalf("AbortJob returned error: %v", err)
	}
	if got := f.bulkRequests(); got != 0 {
		t.Fatalf("expected no bulk request when start time is unknown, got %d", got)
	}
}

// TestAbortJobNoRefsIsNoop verifies that a job with no refs is not aborted:
// refs are part of the bulk selector and the API cannot filter by job name, so
// aborting without them risks matching unrelated jobs sharing type/state.
func TestAbortJobNoRefsIsNoop(t *testing.T) {
	start := settledStart()
	f := newAbortFixture(t, map[string]*prowjobs.ProwJob{
		"job-exec-123": testJob(prowjobs.PendingState, prowjobs.PostsubmitJob, nil, start, "eastus"),
	})

	if err := f.client().AbortJob(testContext(), "job-exec-123"); err != nil {
		t.Fatalf("AbortJob returned error: %v", err)
	}
	if got := f.bulkRequests(); got != 0 {
		t.Fatalf("expected no bulk request when refs are missing, got %d", got)
	}
}

// TestAbortJobSkipsWhenRegionSharesWindow verifies that when another region's
// execution of the same job started in the same second (and is therefore
// indistinguishable to the region-blind, second-precise bulk API), AbortJob
// refuses to fire rather than cancel the sibling region's job.
func TestAbortJobSkipsWhenRegionSharesWindow(t *testing.T) {
	start := settledStart()
	f := newAbortFixture(t, map[string]*prowjobs.ProwJob{
		"exec-eastus": testJob(prowjobs.PendingState, prowjobs.PostsubmitJob, postsubmitRefs(), start, "eastus"),
		"exec-westus": testJob(prowjobs.PendingState, prowjobs.PostsubmitJob, postsubmitRefs(), start, "westus"),
	})

	if err := f.client().AbortJob(testContext(), "exec-eastus"); err != nil {
		t.Fatalf("AbortJob returned error: %v", err)
	}
	if got := f.bulkRequests(); got != 0 {
		t.Fatalf("expected no bulk request when a sibling region shares the window, got %d", got)
	}
}

// TestAbortJobAbortsWhenRegionsDifferInTime verifies that concurrent regional
// executions which started in different seconds do not block the abort: the
// target is isolable, so exactly one bulk request is issued for our window.
func TestAbortJobAbortsWhenRegionsDifferInTime(t *testing.T) {
	start := settledStart()
	f := newAbortFixture(t, map[string]*prowjobs.ProwJob{
		"exec-eastus": testJob(prowjobs.PendingState, prowjobs.PostsubmitJob, postsubmitRefs(), start, "eastus"),
		"exec-westus": testJob(prowjobs.PendingState, prowjobs.PostsubmitJob, postsubmitRefs(), start.Add(5*time.Second), "westus"),
	})

	if err := f.client().AbortJob(testContext(), "exec-eastus"); err != nil {
		t.Fatalf("AbortJob returned error: %v", err)
	}
	if got := f.bulkRequests(); got != 1 {
		t.Fatalf("expected exactly 1 bulk request, got %d", got)
	}

	f.mu.Lock()
	req := f.lastBulk
	f.mu.Unlock()
	if req == nil {
		t.Fatal("bulk request body was not captured")
	}
	if !req.GetStartedAfter().AsTime().Equal(start) {
		t.Errorf("window anchored at %v, want %v (the target region's start)", req.GetStartedAfter().AsTime(), start)
	}
}

// TestAbortJobSkipsWhenSiblingInAnotherStateSharesWindow covers the race where two
// executions are created in the same second but only one has reached pending when
// the executions are listed. Gangway evaluates the bulk selector asynchronously, so
// a queued sibling can become pending and fall into the window afterwards.
func TestAbortJobSkipsWhenSiblingInAnotherStateSharesWindow(t *testing.T) {
	start := settledStart()
	f := newAbortFixture(t, map[string]*prowjobs.ProwJob{
		"exec-eastus": testJob(prowjobs.PendingState, prowjobs.PostsubmitJob, postsubmitRefs(), start, "eastus"),
		"exec-westus": testJob(prowjobs.TriggeredState, prowjobs.PostsubmitJob, postsubmitRefs(), start, "westus"),
	})

	if err := f.client().AbortJob(testContext(), "exec-eastus"); err != nil {
		t.Fatalf("AbortJob returned error: %v", err)
	}
	if got := f.bulkRequests(); got != 0 {
		t.Fatalf("expected no bulk request when a queued sibling shares the window, got %d", got)
	}
}

// TestAbortJobSkipsWhenExecutionListOmitsTarget verifies that an execution list
// without the target is not treated as proof of isolation. Gangway selects the bulk
// abort by label, so a lookup that misses the target says nothing about the window.
func TestAbortJobSkipsWhenExecutionListOmitsTarget(t *testing.T) {
	start := settledStart()
	f := newAbortFixture(t, map[string]*prowjobs.ProwJob{
		"job-exec-123": testJob(prowjobs.PendingState, prowjobs.PostsubmitJob, postsubmitRefs(), start, "eastus"),
	})
	f.emptyExecutionList.Store(true)

	if err := f.client().AbortJob(testContext(), "job-exec-123"); err != nil {
		t.Fatalf("AbortJob returned error: %v", err)
	}
	if got := f.bulkRequests(); got != 0 {
		t.Fatalf("expected no bulk request when the target is missing from the execution list, got %d", got)
	}
}

func TestAbortJobUsesStoredJobLabel(t *testing.T) {
	const longJobName = "branch-ci-Azure-ARO-HCP-main-e2e-integration-e2e-parallel-all-regions"
	for _, tc := range []struct {
		name     string
		jobLabel string
		wantBulk int32
	}{
		{name: "truncated label", jobLabel: longJobName[:63], wantBulk: 1},
		{name: "missing label"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := testJob(prowjobs.PendingState, prowjobs.PostsubmitJob, postsubmitRefs(), settledStart(), "eastus")
			target.Spec.Job = longJobName
			delete(target.Labels, kube.ProwJobAnnotation)
			if tc.jobLabel != "" {
				target.Labels[kube.ProwJobAnnotation] = tc.jobLabel
			}
			f := newAbortFixture(t, map[string]*prowjobs.ProwJob{"target": target})
			if err := f.client().AbortJob(testContext(), "target"); err != nil {
				t.Fatal(err)
			}
			if got := f.bulkRequests(); got != tc.wantBulk {
				t.Fatalf("bulk requests = %d, want %d", got, tc.wantBulk)
			}
		})
	}
}

// TestAbortJobSkipsWhenSiblingHasNoStartTime verifies that an execution whose start
// time cannot be read blocks the abort instead of being assumed out of the window.
func TestAbortJobSkipsWhenSiblingHasNoStartTime(t *testing.T) {
	start := settledStart()
	f := newAbortFixture(t, map[string]*prowjobs.ProwJob{
		"exec-eastus": testJob(prowjobs.PendingState, prowjobs.PostsubmitJob, postsubmitRefs(), start, "eastus"),
		"exec-westus": testJob(prowjobs.TriggeredState, prowjobs.PostsubmitJob, postsubmitRefs(), time.Time{}, "westus"),
	})

	if err := f.client().AbortJob(testContext(), "exec-eastus"); err != nil {
		t.Fatalf("AbortJob returned error: %v", err)
	}
	if got := f.bulkRequests(); got != 0 {
		t.Fatalf("expected no bulk request when a sibling has no start time, got %d", got)
	}
}

// TestAbortJobIgnoresTerminalSibling verifies that a completed execution created in
// the same second does not block the abort: a terminal job cannot return to the
// pending state the bulk update selects on.
func TestAbortJobIgnoresTerminalSibling(t *testing.T) {
	start := settledStart()
	f := newAbortFixture(t, map[string]*prowjobs.ProwJob{
		"exec-eastus": testJob(prowjobs.PendingState, prowjobs.PostsubmitJob, postsubmitRefs(), start, "eastus"),
		"exec-westus": testJob(prowjobs.SuccessState, prowjobs.PostsubmitJob, postsubmitRefs(), start, "westus"),
	})

	if err := f.client().AbortJob(testContext(), "exec-eastus"); err != nil {
		t.Fatalf("AbortJob returned error: %v", err)
	}
	if got := f.bulkRequests(); got != 1 {
		t.Fatalf("expected exactly 1 bulk request despite a terminal sibling in the same second, got %d", got)
	}
}

// TestAbortJobIgnoresSiblingFromAnotherRepo verifies that an execution matching the
// type and start second but not the org/repo selector does not block the abort.
func TestAbortJobIgnoresSiblingFromAnotherRepo(t *testing.T) {
	start := settledStart()
	otherRefs := &prowjobs.Refs{Org: "Azure", Repo: "ARO-Tools", BaseRef: "main", BaseSHA: "deadbeef"}
	f := newAbortFixture(t, map[string]*prowjobs.ProwJob{
		"exec-eastus": testJob(prowjobs.PendingState, prowjobs.PostsubmitJob, postsubmitRefs(), start, "eastus"),
		"exec-other":  testJob(prowjobs.PendingState, prowjobs.PostsubmitJob, otherRefs, start, "westus"),
	})

	if err := f.client().AbortJob(testContext(), "exec-eastus"); err != nil {
		t.Fatalf("AbortJob returned error: %v", err)
	}
	if got := f.bulkRequests(); got != 1 {
		t.Fatalf("expected exactly 1 bulk request despite a sibling from another repo, got %d", got)
	}
}

func TestAbortJobSkipsSiblingWithMatchingStoredRefsLabels(t *testing.T) {
	start := settledStart()
	refs := postsubmitRefs()
	sibling := testJob(prowjobs.PendingState, prowjobs.PostsubmitJob, nil, start, "westus")
	sibling.Spec.ExtraRefs = []prowjobs.Refs{*refs}
	sibling.Labels[kube.OrgLabel] = refs.Org
	sibling.Labels[kube.RepoLabel] = refs.Repo
	f := newAbortFixture(t, map[string]*prowjobs.ProwJob{
		"target":  testJob(prowjobs.PendingState, prowjobs.PostsubmitJob, refs, start, "eastus"),
		"sibling": sibling,
	})
	if err := f.client().AbortJob(testContext(), "target"); err != nil {
		t.Fatal(err)
	}
	if got := f.bulkRequests(); got != 0 {
		t.Fatalf("bulk requests = %d, want none when a sibling matches the stored refs labels", got)
	}
}

// TestAbortJobSkipsWhenCreationSecondIsStillOpen covers the remaining window where a
// same-name execution created after the isolation check could still share the target's
// creation second: while that second is open, a job created a moment later lands inside
// the bulk window and cannot appear in the list yet.
func TestAbortJobSkipsWhenCreationSecondIsStillOpen(t *testing.T) {
	f := newAbortFixture(t, map[string]*prowjobs.ProwJob{
		"job-exec-123": testJob(prowjobs.PendingState, prowjobs.PostsubmitJob, postsubmitRefs(), time.Now().Truncate(time.Second), "eastus"),
	})

	if err := f.client().AbortJob(testContext(), "job-exec-123"); err != nil {
		t.Fatalf("AbortJob returned error: %v", err)
	}
	if got := f.bulkRequests(); got != 0 {
		t.Fatalf("expected no bulk request while the creation second is still open, got %d", got)
	}
}

// TestAbortJobSkipsWhenRefsIncomplete verifies that a refs object missing org or
// repo blocks the abort: Gangway drops an empty refs label, which would broaden the
// match to every repository sharing the type, state and window.
func TestAbortJobSkipsWhenRefsIncomplete(t *testing.T) {
	f := newAbortFixture(t, map[string]*prowjobs.ProwJob{
		"job-exec-123": testJob(prowjobs.PendingState, prowjobs.PostsubmitJob, &prowjobs.Refs{Org: "Azure"}, settledStart(), "eastus"),
	})

	if err := f.client().AbortJob(testContext(), "job-exec-123"); err != nil {
		t.Fatalf("AbortJob returned error: %v", err)
	}
	if got := f.bulkRequests(); got != 0 {
		t.Fatalf("expected no bulk request with incomplete refs, got %d", got)
	}
}

// TestAbortJobSkipsWhenJobTypeHasNoSelector verifies that a job type Gangway cannot
// filter on blocks the abort, since the type label would be dropped from the bulk
// selector and every other type would match the window.
func TestAbortJobSkipsWhenJobTypeHasNoSelector(t *testing.T) {
	f := newAbortFixture(t, map[string]*prowjobs.ProwJob{
		"job-exec-123": testJob(prowjobs.PendingState, prowjobs.BatchJob, postsubmitRefs(), settledStart(), "eastus"),
	})

	if err := f.client().AbortJob(testContext(), "job-exec-123"); err != nil {
		t.Fatalf("AbortJob returned error: %v", err)
	}
	if got := f.bulkRequests(); got != 0 {
		t.Fatalf("expected no bulk request for a type without a selector label, got %d", got)
	}
}

// TestGetJobStatusPreservesProwURLQuery verifies that a query already present on the
// configured Prow URL is kept and the prowjob parameter is merged into it, instead of
// being appended after a second question mark.
func TestGetJobStatusPreservesProwURLQuery(t *testing.T) {
	f := newAbortFixture(t, map[string]*prowjobs.ProwJob{
		"job-exec-123": testJob(prowjobs.PendingState, prowjobs.PostsubmitJob, postsubmitRefs(), settledStart(), "eastus"),
	})

	c := NewClient("test-token", f.srv.URL, f.srv.URL+"/prowjob?tenant=ci")
	job, err := c.GetJobStatus(testContext(), "job-exec-123")
	if err != nil {
		t.Fatalf("GetJobStatus returned error: %v", err)
	}
	if job.Spec.Job != testJobName {
		t.Errorf("job name = %q, want %q", job.Spec.Job, testJobName)
	}
}

// TestWaitForCompletionParentDeadlineDoesNotAbort verifies that a deadline on the
// caller's context is not treated as a cancellation: only an explicit cancel should
// abort the job, so an expired parent leaves it running.
func TestWaitForCompletionParentDeadlineDoesNotAbort(t *testing.T) {
	f := newAbortFixture(t, map[string]*prowjobs.ProwJob{
		"job-exec-123": testJob(prowjobs.PendingState, prowjobs.PostsubmitJob, postsubmitRefs(), settledStart(), "eastus"),
	})

	m := NewMonitor(f.client(), MonitorConfig{
		PollInterval:         5 * time.Millisecond,
		Timeout:              time.Hour,
		GatePromotion:        true,
		AbortOnCancel:        true,
		MaxAutoRetryFailures: DefaultMaxEV2AutoRetryFailures,
	})

	ctx, cancel := context.WithTimeout(logr.NewContext(context.Background(), logr.Discard()), 50*time.Millisecond)
	defer cancel()

	if err := m.WaitForCompletion(ctx, logr.Discard(), "job-exec-123"); err == nil {
		t.Fatal("expected an error when the parent context expires, got nil")
	}
	if got := f.bulkRequests(); got != 0 {
		t.Fatalf("expected no abort request for a parent deadline, got %d", got)
	}
}

// TestAbortJobSkipsWhenExecutionEntryHasNoID verifies that a non-terminal list entry
// the check cannot identify blocks the abort: it can match the bulk selector and there
// is no way to place it outside the target's window.
func TestAbortJobSkipsWhenExecutionEntryHasNoID(t *testing.T) {
	f := newAbortFixture(t, map[string]*prowjobs.ProwJob{
		"job-exec-123": testJob(prowjobs.PendingState, prowjobs.PostsubmitJob, postsubmitRefs(), settledStart(), "eastus"),
	})
	f.anonymousExecution.Store(true)

	if err := f.client().AbortJob(testContext(), "job-exec-123"); err != nil {
		t.Fatalf("AbortJob returned error: %v", err)
	}
	if got := f.bulkRequests(); got != 0 {
		t.Fatalf("expected no bulk request when an unidentifiable execution is listed, got %d", got)
	}
}

// TestAbortJobPreservesGangwayURLQuery verifies that query parameters configured on
// the gangway URL survive the execution list request instead of being replaced by the
// list parameters.
func TestAbortJobPreservesGangwayURLQuery(t *testing.T) {
	f := newAbortFixture(t, map[string]*prowjobs.ProwJob{
		"job-exec-123": testJob(prowjobs.PendingState, prowjobs.PostsubmitJob, postsubmitRefs(), settledStart(), "eastus"),
	})
	f.requireTenant.Store(true)

	c := NewClient("test-token", f.srv.URL+"/v1/executions?tenant=ci", f.srv.URL)
	if err := c.AbortJob(testContext(), "job-exec-123"); err != nil {
		t.Fatalf("AbortJob returned error: %v", err)
	}
	if got := f.bulkRequests(); got != 1 {
		t.Fatalf("expected exactly 1 bulk request when the gangway URL query is preserved, got %d", got)
	}
}

// TestAbortJobIgnoresInheritedStatusOnListQuery verifies that a status parameter
// configured on the gangway URL does not narrow the all-state isolation scan: a queued
// sibling that shares the window still has to be seen and block the abort.
func TestAbortJobIgnoresInheritedStatusOnListQuery(t *testing.T) {
	f := newAbortFixture(t, map[string]*prowjobs.ProwJob{
		"exec-eastus": testJob(prowjobs.PendingState, prowjobs.PostsubmitJob, postsubmitRefs(), settledStart(), "eastus"),
		"exec-westus": testJob(prowjobs.TriggeredState, prowjobs.PostsubmitJob, postsubmitRefs(), settledStart(), "westus"),
	})

	c := NewClient("test-token", f.srv.URL+"/v1/executions?status=PENDING", f.srv.URL)
	if err := c.AbortJob(testContext(), "exec-eastus"); err != nil {
		t.Fatalf("AbortJob returned error: %v", err)
	}
	if got := f.bulkRequests(); got != 0 {
		t.Fatalf("expected no bulk request when the queued sibling is still listed, got %d", got)
	}
}

// TestAbortJobSkipsWhenClusterMissing verifies that a job without a recorded cluster
// blocks the abort: the cluster is part of the bulk selector and an empty value sends
// no constraint, matching the same job type and repository on every build cluster.
func TestAbortJobSkipsWhenClusterMissing(t *testing.T) {
	job := testJob(prowjobs.PendingState, prowjobs.PostsubmitJob, postsubmitRefs(), settledStart(), "eastus")
	job.Spec.Cluster = ""
	f := newAbortFixture(t, map[string]*prowjobs.ProwJob{"job-exec-123": job})

	if err := f.client().AbortJob(testContext(), "job-exec-123"); err != nil {
		t.Fatalf("AbortJob returned error: %v", err)
	}
	if got := f.bulkRequests(); got != 0 {
		t.Fatalf("expected no bulk request when the cluster is missing, got %d", got)
	}
}

// TestAbortJobIgnoresSiblingOnAnotherCluster verifies that an execution on a different
// build cluster does not block the abort, since the cluster constrains the selector.
func TestAbortJobIgnoresSiblingOnAnotherCluster(t *testing.T) {
	sibling := testJob(prowjobs.PendingState, prowjobs.PostsubmitJob, postsubmitRefs(), settledStart(), "westus")
	sibling.Spec.Cluster = "other-cluster"
	f := newAbortFixture(t, map[string]*prowjobs.ProwJob{
		"exec-eastus": testJob(prowjobs.PendingState, prowjobs.PostsubmitJob, postsubmitRefs(), settledStart(), "eastus"),
		"exec-westus": sibling,
	})

	if err := f.client().AbortJob(testContext(), "exec-eastus"); err != nil {
		t.Fatalf("AbortJob returned error: %v", err)
	}
	if got := f.bulkRequests(); got != 1 {
		t.Fatalf("expected exactly 1 bulk request despite a sibling on another cluster, got %d", got)
	}
}

// TestListExecutionsDoesNotRetryClientErrors verifies that a deterministic 4xx from the
// execution list is not retried, since retrying it only consumes the shutdown abort
// budget before the fail-safe skip.
func TestListExecutionsDoesNotRetryClientErrors(t *testing.T) {
	f := newAbortFixture(t, map[string]*prowjobs.ProwJob{
		"job-exec-123": testJob(prowjobs.PendingState, prowjobs.PostsubmitJob, postsubmitRefs(), settledStart(), "eastus"),
	})
	atomic.StoreInt32(&f.listStatus, http.StatusBadRequest)

	if err := f.client().AbortJob(testContext(), "job-exec-123"); err != nil {
		t.Fatalf("AbortJob returned error: %v", err)
	}
	if got := atomic.LoadInt32(&f.listRequests); got != 1 {
		t.Fatalf("expected exactly 1 list request for a 400 response, got %d", got)
	}
	if got := f.bulkRequests(); got != 0 {
		t.Fatalf("expected no bulk request, got %d", got)
	}
}

// waitCtx wraps a discard-logger context with a cancel function.
func waitCtx() (context.Context, context.CancelFunc) {
	return context.WithCancel(logr.NewContext(context.Background(), logr.Discard()))
}

func TestWaitForCompletionAbortsOnCancel(t *testing.T) {
	start := settledStart()
	f := newAbortFixture(t, map[string]*prowjobs.ProwJob{
		"job-exec-123": testJob(prowjobs.PendingState, prowjobs.PostsubmitJob, postsubmitRefs(), start, "eastus"),
	})

	m := NewMonitor(f.client(), MonitorConfig{
		PollInterval:         5 * time.Millisecond,
		Timeout:              time.Hour,
		GatePromotion:        true,
		AbortOnCancel:        true,
		MaxAutoRetryFailures: DefaultMaxEV2AutoRetryFailures,
	})

	ctx, cancel := waitCtx()
	errCh := make(chan error, 1)
	go func() {
		errCh <- m.WaitForCompletion(ctx, logr.Discard(), "job-exec-123")
	}()

	// Let the monitor observe the job at least once, then cancel.
	time.Sleep(30 * time.Millisecond)
	cancel()

	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("expected an error on cancellation, got nil")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("WaitForCompletion did not return after cancellation")
	}

	if got := f.bulkRequests(); got != 1 {
		t.Fatalf("expected exactly 1 abort request, got %d", got)
	}
}

// TestWaitForCompletionAbortsWhenContextLacksLogger guards the fix where
// handleCancellation re-attaches the in-hand logger to the abort context: the
// client methods extract the logger via logr.FromContext, so the abort must
// still fire even when the parent context carries no logger of its own.
func TestWaitForCompletionAbortsWhenContextLacksLogger(t *testing.T) {
	start := settledStart()
	f := newAbortFixture(t, map[string]*prowjobs.ProwJob{
		"job-exec-123": testJob(prowjobs.PendingState, prowjobs.PostsubmitJob, postsubmitRefs(), start, "eastus"),
	})

	m := NewMonitor(f.client(), MonitorConfig{
		PollInterval:         5 * time.Millisecond,
		Timeout:              time.Hour,
		GatePromotion:        true,
		AbortOnCancel:        true,
		MaxAutoRetryFailures: DefaultMaxEV2AutoRetryFailures,
	})

	// Context deliberately has no logger attached.
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- m.WaitForCompletion(ctx, logr.Discard(), "job-exec-123")
	}()

	time.Sleep(30 * time.Millisecond)
	cancel()

	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("expected an error on cancellation, got nil")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("WaitForCompletion did not return after cancellation")
	}

	if got := f.bulkRequests(); got != 1 {
		t.Fatalf("expected exactly 1 abort request despite logger-less context, got %d", got)
	}
}
func TestWaitForCompletionNoAbortWhenDisabled(t *testing.T) {
	start := settledStart()
	f := newAbortFixture(t, map[string]*prowjobs.ProwJob{
		"job-exec-123": testJob(prowjobs.PendingState, prowjobs.PostsubmitJob, postsubmitRefs(), start, "eastus"),
	})

	m := NewMonitor(f.client(), MonitorConfig{
		PollInterval:         5 * time.Millisecond,
		Timeout:              time.Hour,
		GatePromotion:        true,
		AbortOnCancel:        false,
		MaxAutoRetryFailures: DefaultMaxEV2AutoRetryFailures,
	})

	ctx, cancel := waitCtx()
	errCh := make(chan error, 1)
	go func() {
		errCh <- m.WaitForCompletion(ctx, logr.Discard(), "job-exec-123")
	}()

	time.Sleep(30 * time.Millisecond)
	cancel()

	select {
	case <-errCh:
	case <-time.After(2 * time.Second):
		t.Fatal("WaitForCompletion did not return after cancellation")
	}

	if got := f.bulkRequests(); got != 0 {
		t.Fatalf("expected no abort request when abort-on-cancel is disabled, got %d", got)
	}
}

func TestWaitForCompletionTimeoutDoesNotAbort(t *testing.T) {
	start := settledStart()
	f := newAbortFixture(t, map[string]*prowjobs.ProwJob{
		"job-exec-123": testJob(prowjobs.PendingState, prowjobs.PostsubmitJob, postsubmitRefs(), start, "eastus"),
	})

	// Short monitor timeout, parent context never cancelled: this is an internal
	// timeout, which must not abort the job.
	m := NewMonitor(f.client(), MonitorConfig{
		PollInterval:         5 * time.Millisecond,
		Timeout:              20 * time.Millisecond,
		GatePromotion:        true,
		AbortOnCancel:        true,
		MaxAutoRetryFailures: DefaultMaxEV2AutoRetryFailures,
	})

	err := m.WaitForCompletion(testContext(), logr.Discard(), "job-exec-123")
	if err == nil {
		t.Fatal("expected timeout error, got nil")
	}
	if got := f.bulkRequests(); got != 0 {
		t.Fatalf("expected no abort request on internal timeout, got %d", got)
	}
}
