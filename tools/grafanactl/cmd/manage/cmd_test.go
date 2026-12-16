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

package manage

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/fake"
)

const grafanaSucceeded = `{"location":"eastus","properties":{"provisioningState":"Succeeded"}}`

func TestCompleteDoesNotRequireGrafanaEndpoint(t *testing.T) {
	t.Setenv("AZURE_TOKEN_CREDENTIALS", "AzureCLICredential")
	t.Setenv("PATH", t.TempDir())
	validated, err := newReconcileTestOptions().Validate(t.Context())
	require.NoError(t, err)
	_, err = validated.Complete(t.Context())
	require.NoError(t, err)
}

func TestReconcileNewGrafana(t *testing.T) {
	missing := armReply{http.MethodGet, http.StatusNotFound, `{"error":{"code":"ResourceNotFound"}}`}
	created := armReply{http.MethodPut, http.StatusOK, grafanaSucceeded}
	t.Run("create without an endpoint", func(t *testing.T) {
		require.NoError(t, runReconcile(t, newReconcileTestOptions(), missing, created))
	})
	t.Run("report ADX discovery errors after creation", func(t *testing.T) {
		raw := newReconcileTestOptions()
		raw.ADXIntegrationsEnabled = true
		raw.ADXEnvironment, raw.ADXGeographies = "int", "eus"
		require.ErrorContains(t, runReconcile(t, raw, missing, created, emptyDiscovery), "no matching managed Kusto cluster")
	})
	t.Run("dry run without an endpoint or writes", func(t *testing.T) {
		raw := newReconcileTestOptions()
		raw.DryRun = true
		require.NoError(t, runReconcile(t, raw, missing))
	})
}

func TestReconcileExistingGrafana(t *testing.T) {
	for _, test := range []struct {
		name        string
		dryRun      bool
		denyCleanup bool
		wantDeletes int32
	}{
		{name: "delete stale datasource", wantDeletes: 1},
		{name: "preview without deleting", dryRun: true},
		{name: "report cleanup permission error", denyCleanup: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			raw := newReconcileTestOptions()
			raw.DryRun = test.dryRun
			var reads, deletes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.Header().Set("Content-Type", "application/json")
				switch request.Method + " " + request.URL.Path {
				case "GET /api/datasources":
					reads.Add(1)
					if test.denyCleanup {
						writer.WriteHeader(http.StatusForbidden)
						return
					}
					_, _ = io.WriteString(writer, `[{"name":"Managed_Prometheus_stale","type":"prometheus"}]`)
				case "DELETE /api/datasources/name/Managed_Prometheus_stale":
					deletes.Add(1)
					_, _ = io.WriteString(writer, `{}`)
				default:
					t.Errorf("unexpected Grafana request: %s %s", request.Method, request.URL.Path)
					writer.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(server.Close)

			replies := []armReply{{http.MethodGet, http.StatusOK, grafanaSucceeded}}
			if !test.dryRun {
				replies = append(replies, armReply{http.MethodPut, http.StatusOK, grafanaSucceeded})
			}
			replies = append(replies, armReply{http.MethodGet, http.StatusOK, fmt.Sprintf(`{"properties":{"endpoint":%q}}`, server.URL)})
			err := runReconcile(t, raw, replies...)
			if test.denyCleanup {
				require.ErrorContains(t, err, "failed to list Grafana datasources")
			} else {
				require.NoError(t, err)
			}
			assert.EqualValues(t, 1, reads.Load())
			assert.Equal(t, test.wantDeletes, deletes.Load())
		})
	}
}

func TestReconcileLookupErrorsDoNotCreate(t *testing.T) {
	for _, test := range []struct {
		status int
		code   string
	}{
		{http.StatusNotFound, "ResourceGroupNotFound"},
		{http.StatusForbidden, "AuthorizationFailed"},
	} {
		t.Run(test.code, func(t *testing.T) {
			err := runReconcile(t, newReconcileTestOptions(), armReply{http.MethodGet, test.status, fmt.Sprintf(`{"error":{"code":%q}}`, test.code)})
			var responseError *azcore.ResponseError
			require.ErrorAs(t, err, &responseError)
			assert.Equal(t, test.code, responseError.ErrorCode)
		})
	}
}

type armReply struct {
	method string
	status int
	body   string
}

var emptyDiscovery = armReply{http.MethodPost, http.StatusOK, `{"data":[],"count":0,"totalRecords":0}`}

type armTransport func(*http.Request) (*http.Response, error)

func (send armTransport) Do(request *http.Request) (*http.Response, error) {
	return send(request)
}

func newReconcileTestOptions() *RawReconcileOptions {
	raw := DefaultReconcileOptions()
	raw.SubscriptionID = "subscription-id"
	raw.ResourceGroup = "resource-group"
	raw.GrafanaName = "grafana"
	raw.Location = "eastus"
	return raw
}

func runReconcile(t *testing.T, raw *RawReconcileOptions, replies ...armReply) error {
	t.Helper()
	validated, err := raw.Validate(t.Context())
	require.NoError(t, err)
	replies = append([]armReply{emptyDiscovery}, replies...)
	clientOpts := validated.ARMClientOptions()
	clientOpts.Retry.MaxRetries = -1
	clientOpts.Transport = armTransport(func(request *http.Request) (*http.Response, error) {
		t.Helper()
		require.NotEmpty(t, replies, "unexpected %s %s", request.Method, request.URL.Path)
		reply := replies[0]
		replies = replies[1:]
		path := "/subscriptions/subscription-id/resourceGroups/resource-group/providers/Microsoft.Dashboard/grafana/grafana"
		if reply.method == http.MethodPost {
			path = "/providers/Microsoft.ResourceGraph/resources"
		}
		require.Equal(t, reply.method+" "+path, request.Method+" "+request.URL.Path)
		return &http.Response{
			StatusCode: reply.status,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(reply.body)),
			Request:    request,
		}, nil
	})
	completed, err := validated.complete(&fake.TokenCredential{}, clientOpts)
	require.NoError(t, err)
	err = completed.Run(t.Context())
	require.Empty(t, replies, "expected ARM requests were not made")
	return err
}
