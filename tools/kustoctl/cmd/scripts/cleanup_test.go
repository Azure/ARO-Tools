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

package scripts

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	azcorearm "github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/cloud"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/kusto/armkusto/v2"
)

type testCredential struct{}

func (testCredential) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{Token: "test-token", ExpiresOn: time.Now().Add(time.Hour)}, nil
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) Do(req *http.Request) (*http.Response, error) {
	return f(req)
}

func newTestClient(t *testing.T, transport transportFunc) *armkusto.ScriptsClient {
	t.Helper()
	client, err := armkusto.NewScriptsClient("test-subscription", testCredential{}, &azcorearm.ClientOptions{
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
	return client
}

func response(req *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

func testOptions() *RawCleanupOptions {
	opts := DefaultCleanupOptions()
	opts.SubscriptionID = "test-subscription"
	opts.ResourceGroup = "test-rg"
	opts.ClusterName = "test-cluster"
	opts.DatabaseName = "test-db"
	opts.Scripts = []string{"legacy-one", "legacy-two"}
	return opts
}

func TestCleanupWaitsForDeletionBeforeDeletingNextScript(t *testing.T) {
	var pending bool
	var deleted []string
	var polled int
	client := newTestClient(t, func(req *http.Request) (*http.Response, error) {
		switch req.Method {
		case http.MethodDelete:
			if pending {
				return nil, errors.New("started another deletion before the previous deletion finished")
			}
			expectedPrefix := "/subscriptions/test-subscription/resourceGroups/test-rg/providers/Microsoft.Kusto/clusters/test-cluster/databases/test-db/scripts/"
			if !strings.HasPrefix(req.URL.Path, expectedPrefix) {
				return nil, fmt.Errorf("deletion escaped the configured script scope: %s", req.URL.Path)
			}
			deleted = append(deleted, strings.TrimPrefix(req.URL.Path, expectedPrefix))
			pending = true
			resp := response(req, http.StatusAccepted, `{"status":"InProgress"}`)
			resp.Header.Set("Azure-AsyncOperation", "https://arm.example.test/operations/delete-script")
			return resp, nil
		case http.MethodGet:
			if req.URL.Path != "/operations/delete-script" || !pending {
				return nil, fmt.Errorf("unexpected polling request: %s", req.URL.Path)
			}
			pending = false
			polled++
			return response(req, http.StatusOK, `{"status":"Succeeded"}`), nil
		default:
			return nil, fmt.Errorf("unexpected request method: %s", req.Method)
		}
	})

	if err := testOptions().execute(t.Context(), client); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(deleted, []string{"legacy-one", "legacy-two"}) || polled != 2 || pending {
		t.Fatalf("expected only the named, sequential deletions; deleted=%v polled=%d pending=%v", deleted, polled, pending)
	}
}

func TestCleanupContinuesWhenScriptIsAlreadyAbsent(t *testing.T) {
	var calls int
	client := newTestClient(t, func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodDelete {
			return nil, fmt.Errorf("unexpected request method: %s", req.Method)
		}
		calls++
		if calls == 1 {
			return response(req, http.StatusNoContent, ""), nil
		}
		return response(req, http.StatusOK, ""), nil
	})
	if err := testOptions().execute(t.Context(), client); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("expected cleanup to check both named registrations, got %d requests", calls)
	}
}

func TestCleanupStopsOnInitialDeleteError(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		code   string
	}{
		{"authorization failure", http.StatusForbidden, "AuthorizationFailed"},
		{"missing resource group", http.StatusNotFound, "ResourceGroupNotFound"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			client := newTestClient(t, func(req *http.Request) (*http.Response, error) {
				calls++
				body := fmt.Sprintf(`{"error":{"code":%q,"message":"Delete failed"}}`, tc.code)
				return response(req, tc.status, body), nil
			})
			err := testOptions().execute(t.Context(), client)
			var responseError *azcore.ResponseError
			if !errors.As(err, &responseError) || responseError.StatusCode != tc.status || responseError.ErrorCode != tc.code {
				t.Fatalf("expected %s, got %v", tc.code, err)
			}
			if calls != 1 {
				t.Fatalf("expected cleanup to stop after the failed deletion, got %d requests", calls)
			}
		})
	}
}

func TestCleanupStopsOnPollingFailure(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"failed operation", http.StatusOK, `{"status":"Failed","error":{"code":"DeletionFailed","message":"Deletion did not finish"}}`},
		{"missing operation", http.StatusNotFound, `{"error":{"code":"ResourceNotFound","message":"Operation disappeared"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var deleted int
			client := newTestClient(t, func(req *http.Request) (*http.Response, error) {
				if req.Method == http.MethodDelete {
					deleted++
					resp := response(req, http.StatusAccepted, `{"status":"InProgress"}`)
					resp.Header.Set("Azure-AsyncOperation", "https://arm.example.test/operations/delete-script")
					return resp, nil
				}
				return response(req, tc.status, tc.body), nil
			})
			err := testOptions().execute(t.Context(), client)
			if err == nil || !strings.Contains(err.Error(), "wait for deletion") {
				t.Fatalf("expected polling failure, got %v", err)
			}
			if deleted != 1 {
				t.Fatalf("expected cleanup to stop after the failed operation, got %d deletions", deleted)
			}
		})
	}
}

func TestCleanupDryRunDoesNotUseAzure(t *testing.T) {
	t.Setenv("AZURE_TOKEN_CREDENTIALS", "invalid-test-credential")
	cmd := NewScriptsCommand()
	cmd.SetArgs([]string{
		"cleanup", "--subscription-id=test-subscription", "--resource-group=test-rg",
		"--cluster=test-cluster", "--database=test-db", "--script=legacy-one",
		"--script=legacy-two", "--dry-run",
	})
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestDisabledCleanupDoesNotUseAzure(t *testing.T) {
	t.Setenv("AZURE_TOKEN_CREDENTIALS", "invalid-test-credential")
	if err := (&RawCleanupOptions{Enabled: false}).Run(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestCleanupRejectsInvalidScopeOrScriptList(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*RawCleanupOptions)
	}{
		{"missing scope", func(o *RawCleanupOptions) { o.SubscriptionID = "" }},
		{"scope traversal", func(o *RawCleanupOptions) { o.DatabaseName = "../other-db" }},
		{"empty list", func(o *RawCleanupOptions) { o.Scripts = nil }},
		{"empty name", func(o *RawCleanupOptions) { o.Scripts[1] = "" }},
		{"script traversal", func(o *RawCleanupOptions) { o.Scripts[1] = "../other-script" }},
		{"wildcard", func(o *RawCleanupOptions) { o.Scripts[1] = "*" }},
		{"duplicate name", func(o *RawCleanupOptions) { o.Scripts[1] = o.Scripts[0] }},
		{"nonpositive timeout", func(o *RawCleanupOptions) { o.Timeout = 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := testOptions()
			tc.mutate(opts)
			if err := opts.validate(); err == nil {
				t.Fatal("expected invalid cleanup options to be rejected")
			}
		})
	}
}
