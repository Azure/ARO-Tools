// Copyright 2026 Microsoft Corporation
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

package cleanpermissions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/go-logr/logr/testr"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/cloud"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/kusto/armkusto/v2"
)

type testCredential struct{}

func (testCredential) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{Token: "test-token", ExpiresOn: time.Now().Add(time.Hour)}, nil
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) Do(req *http.Request) (*http.Response, error) { return f(req) }

func newTestClients(t *testing.T, transport transportFunc) *armkusto.ClientFactory {
	t.Helper()
	clients, err := armkusto.NewClientFactory("test-subscription", testCredential{}, &arm.ClientOptions{
		ClientOptions: azcore.ClientOptions{
			Transport: transport,
			Retry:     policy.RetryOptions{MaxRetries: -1},
			Cloud: cloud.Configuration{
				Services: map[cloud.ServiceName]cloud.ServiceConfiguration{
					cloud.ResourceManager: {Endpoint: "https://arm.example.test", Audience: "https://arm.example.test"},
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return clients
}

func completedTestOptions(t *testing.T, raw *RawOptions, logger logr.Logger, clients *armkusto.ClientFactory) *CompletedOptions {
	t.Helper()
	validated, err := raw.Validate()
	if err != nil {
		t.Fatal(err)
	}
	return &CompletedOptions{
		completedOptions: &completedOptions{
			RawOptions: *validated.RawOptions,
			clients:    clients,
			logger:     logger,
		},
	}
}

func response(req *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

const (
	clusterListPath = "/subscriptions/test-subscription/providers/Microsoft.Kusto/clusters"
	clusterPath     = "/subscriptions/test-subscription/resourceGroups/test-rg/providers/Microsoft.Kusto/clusters/cluster"
	assignmentPath  = clusterPath + "/principalAssignments"
	databasePath    = clusterPath + "/databases"
)

const databasePrincipals = `{"value":[
	{"name":"AME User","role":"Admin","type":"User","email":"person@AME.GBL","fqn":"aaduser=one;other","appId":""},
	{"name":"AME User","role":"Viewer","type":"User","email":"person@AME.GBL","fqn":"aaduser=one;other","appId":""},
	{"name":"Tenant User","role":"Ingestor","type":"User","fqn":"aaduser=two;33E01921-4D64-4F8C-A055-5BDAFFD5E33D"},
	{"name":"Display Tenant User","role":"Viewer","type":"User","tenantName":"MS Azure Cloud"},
	{"name":"Other User","role":"Admin","type":"User","email":"other@example.com"},
	{"name":"AME Group","role":"Viewer","type":"Group","tenantName":"MS Azure Cloud"},
	{"name":"IncidentAutomationMSI","role":"Admin","type":"App","appId":"automation-app","fqn":"aadapp=automation-app;33e01921-4d64-4f8c-a055-5bdaffd5e33d"}
]}`

func fixtureRead(req *http.Request) (*http.Response, error) {
	switch req.Method + " " + req.URL.Path {
	case "GET " + clusterListPath:
		return response(req, http.StatusOK, fmt.Sprintf(`{"value":[{"id":%q,"name":"cluster"}]}`, clusterPath)), nil
	case "GET " + assignmentPath:
		return response(req, http.StatusOK, `{"value":[
			{"name":"cluster/ame-user","properties":{"principalType":"User","principalId":"person@ame.gbl","role":"AllDatabasesAdmin"}},
			{"name":"ame-tenant-user","properties":{"principalType":"User","principalId":"object-id","tenantId":"33e01921-4d64-4f8c-a055-5bdaffd5e33d","role":"AllDatabasesViewer"}},
			{"name":"ame-app","properties":{"principalType":"App","principalId":"app-id","tenantId":"33e01921-4d64-4f8c-a055-5bdaffd5e33d","role":"AllDatabasesAdmin"}},
			{"name":"other-user","properties":{"principalType":"User","principalId":"person@example.com","role":"AllDatabasesAdmin"}}
		]}`), nil
	case "GET " + databasePath:
		if req.URL.Query().Get("$skiptoken") == "next" {
			return response(req, http.StatusOK, `{"value":[{"name":"db-two","kind":"ReadOnly"}]}`), nil
		}
		return response(req, http.StatusOK, fmt.Sprintf(`{"value":[{"name":"cluster/db-one","kind":"ReadWrite"}],"nextLink":%q}`,
			"https://arm.example.test"+databasePath+"?$skiptoken=next")), nil
	case "POST " + databasePath + "/db-one/listPrincipals", "POST " + databasePath + "/db-two/listPrincipals":
		return response(req, http.StatusOK, databasePrincipals), nil
	default:
		return nil, fmt.Errorf("unexpected request: %s %s", req.Method, req.URL)
	}
}

func TestDryRunOnlyReadsAndReports(t *testing.T) {
	var calls int
	clients := newTestClients(t, func(req *http.Request) (*http.Response, error) {
		calls++
		return fixtureRead(req)
	})
	var logs string
	logger := funcr.New(func(_, line string) { logs += line + "\n" }, funcr.Options{})
	if err := completedTestOptions(t, testOptions(), logger, clients).execute(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls != 6 {
		t.Fatalf("expected cluster, assignments, both database pages, and both principal lists; got %d calls", calls)
	}
	if strings.Count(logs, "Would remove cluster") != 2 || strings.Count(logs, "Would remove database") != 8 {
		t.Fatalf("expected all ten matches in dry-run report:\n%s", logs)
	}
}

func TestExecuteWaitsForClusterDeletionAndPreservesDatabasePayloads(t *testing.T) {
	var pending bool
	var deleted []string
	var removals []string
	var polled int
	clients := newTestClients(t, func(req *http.Request) (*http.Response, error) {
		if pending && req.URL.Path != "/operations/delete" {
			t.Fatalf("next operation started before deletion completed: %s", req.URL)
		}
		switch {
		case req.Method == http.MethodDelete:
			deleted = append(deleted, req.URL.Path)
			pending = true
			resp := response(req, http.StatusAccepted, `{"status":"InProgress"}`)
			resp.Header.Set("Azure-AsyncOperation", "https://arm.example.test/operations/delete")
			return resp, nil
		case req.URL.Path == "/operations/delete":
			pending = false
			polled++
			return response(req, http.StatusOK, `{"status":"Succeeded"}`), nil
		case strings.HasSuffix(req.URL.Path, "/removePrincipals"):
			if req.Method != http.MethodPost {
				t.Fatalf("expected POST removePrincipals, got %s", req.Method)
			}
			var body struct {
				Value []map[string]interface{} `json:"value"`
			}
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if len(body.Value) != 1 || body.Value[0]["type"] != "User" {
				t.Fatalf("must remove exactly one matching user/role: %+v", body.Value)
			}
			p := body.Value[0]
			name := p["name"].(string)
			if name == "AME User" && (p["email"] != "person@AME.GBL" || p["fqn"] != "aaduser=one;other" || p["appId"] != "") {
				t.Fatalf("identity fields were not preserved: %+v", p)
			}
			removals = append(removals, req.URL.Path+":"+name+":"+p["role"].(string))
			return response(req, http.StatusOK, `{"value":[]}`), nil
		default:
			return fixtureRead(req)
		}
	})
	opts := testOptions()
	opts.Execute = true
	if err := completedTestOptions(t, opts, testr.New(t), clients).execute(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(deleted, []string{assignmentPath + "/ame-user", assignmentPath + "/ame-tenant-user"}) || pending || polled != 2 {
		t.Fatalf("unexpected cluster deletions: %v, polled=%d pending=%v", deleted, polled, pending)
	}
	var want []string
	for _, database := range []string{"db-one", "db-two"} {
		for _, principal := range []string{"AME User:Admin", "AME User:Viewer", "Tenant User:Ingestor", "Display Tenant User:Viewer"} {
			want = append(want, databasePath+"/"+database+"/removePrincipals:"+principal)
		}
	}
	if !slices.Equal(removals, want) {
		t.Fatalf("database removals = %v, want %v", removals, want)
	}
}

func TestErrorsAreReportedAndOtherScopesStillProcessed(t *testing.T) {
	for _, tc := range []struct {
		name, method, path, message string
	}{
		{"cluster assignments", "GET", assignmentPath, "list cluster assignments"},
		{"database discovery", "GET", databasePath, "list databases"},
		{"principal discovery", "POST", databasePath + "/db-one/listPrincipals", "list principals"},
		{"cluster delete", "DELETE", assignmentPath + "/ame-user", "remove cluster assignment"},
		{"database removal", "POST", databasePath + "/db-one/removePrincipals", "remove database principal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var otherClusterVisited, nextAssignmentDeleted, nextDatabaseVisited bool
			clients := newTestClients(t, func(req *http.Request) (*http.Response, error) {
				mu.Lock()
				defer mu.Unlock()
				if req.Method == tc.method && req.URL.Path == tc.path {
					return response(req, http.StatusForbidden, `{"error":{"code":"Forbidden","message":"test failure"}}`), nil
				}
				if req.URL.Path == clusterListPath {
					return response(req, http.StatusOK, fmt.Sprintf(`{"value":[{"id":%q},{"id":%q}]}`, clusterPath, clusterPath+"-two")), nil
				}
				if strings.HasPrefix(req.URL.Path, clusterPath+"-two/") {
					otherClusterVisited = true
					return response(req, http.StatusOK, `{"value":[]}`), nil
				}
				if strings.Contains(req.URL.Path, "/db-two/") {
					nextDatabaseVisited = true
				}
				if req.Method == http.MethodDelete {
					nextAssignmentDeleted = req.URL.Path == assignmentPath+"/ame-tenant-user"
					return response(req, http.StatusNoContent, ""), nil
				}
				if strings.HasSuffix(req.URL.Path, "/removePrincipals") {
					return response(req, http.StatusOK, `{"value":[]}`), nil
				}
				return fixtureRead(req)
			})
			opts := testOptions()
			opts.Execute = true
			var logs string
			logger := funcr.New(func(_, line string) { logs += line + "\n" }, funcr.Options{})
			err := completedTestOptions(t, opts, logger, clients).execute(t.Context())
			var responseError *azcore.ResponseError
			if !errors.As(err, &responseError) || responseError.StatusCode != http.StatusForbidden || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("expected contextual Azure error for %s, got %v", tc.name, err)
			}
			if !strings.Contains(logs, "Permission cleanup failed") || !strings.Contains(logs, tc.message) {
				t.Fatalf("expected error to reach the explicitly supplied logger, got:\n%s", logs)
			}
			if !otherClusterVisited || (tc.name != "database discovery" && !nextDatabaseVisited) || (tc.name == "cluster delete" && nextAssignmentDeleted) {
				t.Fatalf("failure must not skip unrelated scopes: cluster=%v database=%v assignment=%v", otherClusterVisited, nextDatabaseVisited, nextAssignmentDeleted)
			}
		})
	}
}

func TestPollingFailureIsReported(t *testing.T) {
	clients := newTestClients(t, func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodDelete {
			resp := response(req, http.StatusAccepted, `{"status":"InProgress"}`)
			resp.Header.Set("Azure-AsyncOperation", "https://arm.example.test/operations/delete")
			return resp, nil
		}
		if req.URL.Path == "/operations/delete" {
			return response(req, http.StatusOK, `{"status":"Failed","error":{"code":"DeletionFailed","message":"test failure"}}`), nil
		}
		if strings.HasSuffix(req.URL.Path, "/removePrincipals") {
			return response(req, http.StatusOK, `{"value":[]}`), nil
		}
		return fixtureRead(req)
	})
	opts := testOptions()
	opts.Execute = true
	err := completedTestOptions(t, opts, testr.New(t), clients).execute(t.Context())
	if err == nil || !strings.Contains(err.Error(), "DeletionFailed") || !strings.Contains(err.Error(), "ame-tenant-user") {
		t.Fatalf("expected both failed asynchronous deletions to be reported, got %v", err)
	}
}

func TestUnknownDeletionOutcomeStopsClusterWritesAndContinuesOtherClusters(t *testing.T) {
	for _, tc := range []struct {
		name           string
		requestErr     error
		initial        bool
		missingPollURL bool
	}{
		{name: "polling transport", requestErr: errors.New("polling connection lost")},
		{name: "polling http"},
		{name: "initial transport", initial: true, requestErr: errors.New("DELETE response lost")},
		{name: "initial http", initial: true},
		{name: "accepted without polling URL", initial: true, missingPollURL: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const healthyClusterPath = clusterPath + "-two"
			var mu sync.Mutex
			var writes []string
			clients := newTestClients(t, func(req *http.Request) (*http.Response, error) {
				mu.Lock()
				defer mu.Unlock()
				if req.Method == http.MethodDelete || strings.HasSuffix(req.URL.Path, "/removePrincipals") {
					writes = append(writes, req.Method+" "+req.URL.Path)
				}
				switch {
				case req.URL.Path == clusterListPath:
					return response(req, http.StatusOK, fmt.Sprintf(`{"value":[{"id":%q},{"id":%q}]}`, clusterPath, healthyClusterPath)), nil
				case req.Method == http.MethodDelete && req.URL.Path == assignmentPath+"/ame-user":
					if tc.initial {
						if tc.requestErr != nil {
							return nil, tc.requestErr
						}
						if tc.missingPollURL {
							return response(req, http.StatusAccepted, ""), nil
						}
						return response(req, http.StatusServiceUnavailable, `{"error":{"code":"DeletionUnavailable","message":"delete unavailable"}}`), nil
					}
					resp := response(req, http.StatusAccepted, `{"status":"InProgress"}`)
					resp.Header.Set("Azure-AsyncOperation", "https://arm.example.test/operations/delete")
					return resp, nil
				case req.URL.Path == "/operations/delete":
					if tc.requestErr != nil {
						return nil, tc.requestErr
					}
					return response(req, http.StatusServiceUnavailable, `{"error":{"code":"PollingUnavailable","message":"polling unavailable"}}`), nil
				case req.Method == http.MethodDelete:
					return response(req, http.StatusNoContent, ""), nil
				case strings.HasSuffix(req.URL.Path, "/removePrincipals"):
					return response(req, http.StatusOK, `{"value":[]}`), nil
				case req.URL.Path == healthyClusterPath+"/principalAssignments":
					return response(req, http.StatusOK, `{"value":[{"name":"healthy-user","properties":{"principalType":"User","principalId":"person@ame.gbl","role":"AllDatabasesAdmin"}}]}`), nil
				case req.URL.Path == healthyClusterPath+"/databases":
					return response(req, http.StatusOK, `{"value":[{"name":"db","kind":"ReadWrite"}]}`), nil
				case req.URL.Path == healthyClusterPath+"/databases/db/listPrincipals":
					return response(req, http.StatusOK, databasePrincipals), nil
				default:
					return fixtureRead(req)
				}
			})
			opts := testOptions()
			opts.Execute = true
			err := completedTestOptions(t, opts, testr.New(t), clients).execute(t.Context())
			if err == nil || !strings.Contains(err.Error(), "cluster assignment test-rg/cluster/ame-user") {
				t.Fatalf("expected contextual deletion error, got %v", err)
			}
			if tc.requestErr != nil {
				if !errors.Is(err, tc.requestErr) {
					t.Fatalf("expected transport error to be preserved, got %v", err)
				}
			} else if tc.missingPollURL {
				if !strings.Contains(err.Error(), "response is missing polling URL") {
					t.Fatalf("expected poller initialization error, got %v", err)
				}
			} else {
				var responseError *azcore.ResponseError
				if !errors.As(err, &responseError) || responseError.StatusCode != http.StatusServiceUnavailable {
					t.Fatalf("expected HTTP error to be preserved, got %v", err)
				}
			}
			want := []string{
				"DELETE " + assignmentPath + "/ame-user",
				"DELETE " + healthyClusterPath + "/principalAssignments/healthy-user",
			}
			for range 4 {
				want = append(want, "POST "+healthyClusterPath+"/databases/db/removePrincipals")
			}
			slices.Sort(writes)
			slices.Sort(want)
			if !slices.Equal(writes, want) {
				t.Fatalf("must stop all writes on the affected cluster and complete healthy cluster writes: got %v, want %v", writes, want)
			}
		})
	}
}

func TestPendingDeletionPreservesCompletedCountsAndEarlierErrors(t *testing.T) {
	pollErr := errors.New("polling connection lost")
	var writes []string
	clients := newTestClients(t, func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodDelete || strings.HasSuffix(req.URL.Path, "/removePrincipals") {
			writes = append(writes, req.Method+" "+req.URL.Path)
		}
		switch {
		case req.Method == http.MethodDelete && req.URL.Path == assignmentPath+"/completed":
			return response(req, http.StatusNoContent, ""), nil
		case req.Method == http.MethodDelete && req.URL.Path == assignmentPath+"/failed":
			resp := response(req, http.StatusAccepted, `{"status":"InProgress"}`)
			resp.Header.Set("Azure-AsyncOperation", "https://arm.example.test/operations/failed")
			return resp, nil
		case req.URL.Path == "/operations/failed":
			return response(req, http.StatusOK, `{"status":"Failed","error":{"code":"DeletionFailed","message":"delete failed"}}`), nil
		case req.Method == http.MethodDelete:
			resp := response(req, http.StatusAccepted, `{"status":"InProgress"}`)
			resp.Header.Set("Azure-AsyncOperation", "https://arm.example.test/operations/delete")
			return resp, nil
		case req.URL.Path == "/operations/delete":
			return nil, pollErr
		case strings.HasSuffix(req.URL.Path, "/removePrincipals"):
			return response(req, http.StatusOK, `{"value":[]}`), nil
		default:
			return fixtureRead(req)
		}
	})
	permissions, err := fetchPermissions(t.Context(), clients)
	if err != nil {
		t.Fatal(err)
	}
	completed := completedTestOptions(t, testOptions(), testr.New(t), clients)
	filtered := filterPermissions(completed, permissions)[0]
	completedName, failedName := "completed", "failed"
	plan := clusterPermissions{
		cluster: filtered.cluster,
		assignments: append([]*armkusto.ClusterPrincipalAssignment{
			{Name: &completedName, Properties: filtered.assignments[0].Properties},
			{Name: &failedName, Properties: filtered.assignments[0].Properties},
		}, filtered.assignments...),
		databases: filtered.databases,
	}
	removed, err := applyClusterPlan(t.Context(), testr.New(t), clients, plan, true)
	var responseError *azcore.ResponseError
	if !errors.Is(err, pollErr) || !errors.As(err, &responseError) || responseError.ErrorCode != "DeletionFailed" {
		t.Fatalf("expected both earlier deletion error and polling error, got %v", err)
	}
	if removed != 1 {
		t.Fatalf("expected completed deletion to remain counted, got %d", removed)
	}
	want := []string{
		"DELETE " + assignmentPath + "/completed",
		"DELETE " + assignmentPath + "/failed",
		"DELETE " + assignmentPath + "/ame-user",
	}
	if !slices.Equal(writes, want) {
		t.Fatalf("must stop all writes after unknown completion: got %v, want %v", writes, want)
	}
}

func TestClusterDiscoveryFailureAndEmptySubscription(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusOK} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var calls int
			clients := newTestClients(t, func(req *http.Request) (*http.Response, error) {
				calls++
				if status == http.StatusOK {
					return response(req, status, `{"value":[]}`), nil
				}
				return response(req, status, `{"error":{"code":"Forbidden","message":"test failure"}}`), nil
			})
			err := completedTestOptions(t, testOptions(), testr.New(t), clients).execute(t.Context())
			if (err == nil) != (status == http.StatusOK) || calls != 1 {
				t.Fatalf("status=%d: err=%v calls=%d", status, err, calls)
			}
		})
	}
}

func TestCancellationAndDeadline(t *testing.T) {
	for _, expired := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		want := context.Canceled
		if expired {
			cancel()
			ctx, cancel = context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
			want = context.DeadlineExceeded
		} else {
			cancel()
		}
		clients := newTestClients(t, func(req *http.Request) (*http.Response, error) {
			t.Fatal("canceled sweep must not reach transport")
			return nil, req.Context().Err()
		})
		err := completedTestOptions(t, testOptions(), testr.New(t), clients).execute(ctx)
		cancel()
		if !errors.Is(err, want) {
			t.Fatalf("expected %v, got %v", want, err)
		}
	}
}

func TestExplicitGroupAndAppOptIn(t *testing.T) {
	var removedGroup, removedApp bool
	clients := newTestClients(t, func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodDelete {
			if req.URL.Path != assignmentPath+"/ame-app" {
				t.Fatalf("unexpected assignment deletion: %s", req.URL.Path)
			}
			return response(req, http.StatusNoContent, ""), nil
		}
		if strings.HasSuffix(req.URL.Path, "/removePrincipals") {
			var body struct {
				Value []map[string]interface{} `json:"value"`
			}
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if len(body.Value) != 1 {
				t.Fatalf("expected one principal, got %v", body.Value)
			}
			p := body.Value[0]
			switch p["type"] {
			case "App":
				removedApp = true
				if p["appId"] != "automation-app" || p["fqn"] != "aadapp=automation-app;33e01921-4d64-4f8c-a055-5bdaffd5e33d" {
					t.Fatalf("app identity fields not preserved: %v", p)
				}
			case "Group":
				removedGroup = true
			default:
				t.Fatalf("only Group and App were opted in, got %v", p)
			}
			return response(req, http.StatusOK, `{"value":[]}`), nil
		}
		return fixtureRead(req)
	})
	opts := testOptions()
	opts.Execute = true
	opts.IncludeTypes = []string{"Group", "App"}
	if err := completedTestOptions(t, opts, testr.New(t), clients).execute(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !removedGroup || !removedApp {
		t.Fatalf("explicitly selected types must be processed: group=%v app=%v", removedGroup, removedApp)
	}
}

func TestCancellationBetweenScopesIsNotSuccess(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var calls int
	clients := newTestClients(t, func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.Path == assignmentPath {
			cancel()
			return response(req, http.StatusOK, `{"value":[]}`), nil
		}
		return fixtureRead(req)
	})
	if err := completedTestOptions(t, testOptions(), testr.New(t), clients).execute(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("incomplete sweep must report cancellation, got %v", err)
	}
	if calls != 2 {
		t.Fatalf("must not start database discovery after cancellation, got %d calls", calls)
	}
}

func TestCompletedOptionsEnforceTimeout(t *testing.T) {
	opts := testOptions()
	opts.Timeout = 20 * time.Millisecond
	clients := newTestClients(t, func(req *http.Request) (*http.Response, error) {
		if _, ok := req.Context().Deadline(); !ok {
			return nil, errors.New("execution did not set a deadline")
		}
		<-req.Context().Done()
		return nil, req.Context().Err()
	})
	completed := completedTestOptions(t, opts, testr.New(t), clients)
	if err := completed.execute(t.Context()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected completed execution to enforce its configured timeout, got %v", err)
	}
}

func TestApplyClusterPlanReturnsSuccessfulRemovalCount(t *testing.T) {
	for _, tc := range []struct {
		name      string
		execute   bool
		fail      bool
		wantCount int
	}{
		{name: "dry run"},
		{name: "success", execute: true, wantCount: 10},
		{name: "initial deletion failure", execute: true, fail: true, wantCount: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clients := newTestClients(t, func(req *http.Request) (*http.Response, error) {
				if req.Method == http.MethodDelete || strings.HasSuffix(req.URL.Path, "/removePrincipals") {
					if !tc.execute {
						return nil, fmt.Errorf("dry-run attempted a mutation: %s", req.URL)
					}
					if tc.fail && (req.URL.Path == assignmentPath+"/ame-user" || strings.Contains(req.URL.Path, "/db-one/")) {
						return response(req, http.StatusForbidden, `{"error":{"code":"Forbidden","message":"test failure"}}`), nil
					}
					if req.Method == http.MethodDelete {
						return response(req, http.StatusNoContent, ""), nil
					}
					return response(req, http.StatusOK, `{"value":[]}`), nil
				}
				return fixtureRead(req)
			})
			permissions, err := fetchPermissions(t.Context(), clients)
			if err != nil {
				t.Fatal(err)
			}
			completed := completedTestOptions(t, testOptions(), testr.New(t), clients)
			plan := filterPermissions(completed, permissions)
			removed, err := applyClusterPlan(t.Context(), testr.New(t), clients, plan[0], tc.execute)
			if removed != tc.wantCount || (err != nil) != tc.fail {
				t.Fatalf("removed=%d, err=%v; want removed=%d, error=%v", removed, err, tc.wantCount, tc.fail)
			}
			if countPermissions(plan) != 10 {
				t.Fatal("execution mutated its plan")
			}
		})
	}
}

func TestPartialDiscoveryStillDeletesKnownPermissionsAndJoinsErrors(t *testing.T) {
	var removals int
	clients := newTestClients(t, func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == databasePath && req.URL.Query().Get("$skiptoken") == "next" {
			return response(req, http.StatusForbidden, `{"error":{"code":"DiscoveryForbidden","message":"second page failed"}}`), nil
		}
		if req.Method == http.MethodDelete {
			removals++
			return response(req, http.StatusNoContent, ""), nil
		}
		if strings.HasSuffix(req.URL.Path, "/removePrincipals") {
			removals++
			return response(req, http.StatusForbidden, `{"error":{"code":"DeletionForbidden","message":"delete failed"}}`), nil
		}
		return fixtureRead(req)
	})
	opts := testOptions()
	opts.Execute = true
	err := completedTestOptions(t, opts, testr.New(t), clients).execute(t.Context())
	if err == nil || !strings.Contains(err.Error(), "DiscoveryForbidden") || !strings.Contains(err.Error(), "DeletionForbidden") {
		t.Fatalf("expected both discovery and deletion errors, got %v", err)
	}
	if removals != 6 {
		t.Fatalf("expected both assignments and first page's four principals attempted, got %d", removals)
	}
}
