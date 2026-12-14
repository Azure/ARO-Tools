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

package entitygroups

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	kustoazure "github.com/Azure/ARO-Tools/tools/kustoctl/internal/azure"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/cloud"
)

const (
	targetSubscription = "00000000-0000-0000-0000-000000000001"
	otherSubscription  = "00000000-0000-0000-0000-000000000002"
)

func clusterIn(subscriptionID, resourceGroup, name string) kustoazure.KustoCluster {
	return kustoazure.KustoCluster{
		Name:     name,
		Location: "eastus",
		URI:      "https://" + name + ".eastus.kusto.windows.net",
		ID:       "/subscriptions/" + subscriptionID + "/resourceGroups/" + resourceGroup + "/providers/Microsoft.Kusto/clusters/" + name,
	}
}

type fakeResourceGroupLister struct {
	clusters []kustoazure.ResourceGroupCluster
	err      error
	calls    int
}

func (f *fakeResourceGroupLister) ListKustoClustersInResourceGroup(_ context.Context, _, _ string) ([]kustoazure.ResourceGroupCluster, error) {
	f.calls++
	return f.clusters, f.err
}

func TestBuildEntityGroupKQL(t *testing.T) {
	clusters := []kustoazure.KustoCluster{
		{Name: "hcp-prod-au", Location: "australiaeast", URI: "https://hcp-prod-au.australiaeast.kusto.windows.net"},
		{Name: "hcp-prod-br", Location: "brazilsouth", URI: "https://hcp-prod-br.brazilsouth.kusto.windows.net"},
		{Name: "hcp-prod-uk", Location: "uksouth", URI: "https://hcp-prod-uk.uksouth.kusto.windows.net"},
	}

	result, err := buildEntityGroupKQL("HCPServiceLogsEG", "ServiceLogs", clusters)
	require.NoError(t, err)

	expected := `.create-or-alter entity_group HCPServiceLogsEG (
    cluster('https://hcp-prod-au.australiaeast.kusto.windows.net').database('ServiceLogs'),
    cluster('https://hcp-prod-br.brazilsouth.kusto.windows.net').database('ServiceLogs'),
    cluster('https://hcp-prod-uk.uksouth.kusto.windows.net').database('ServiceLogs')
)`
	assert.Equal(t, expected, result)
}

func TestBuildEntityGroupKQL_SingleCluster(t *testing.T) {
	clusters := []kustoazure.KustoCluster{
		{Name: "hcp-int-uk", Location: "uksouth", URI: "https://hcp-int-uk.uksouth.kusto.windows.net"},
	}

	result, err := buildEntityGroupKQL("HCPServiceLogsEG", "ServiceLogs", clusters)
	require.NoError(t, err)

	expected := `.create-or-alter entity_group HCPServiceLogsEG (
    cluster('https://hcp-int-uk.uksouth.kusto.windows.net').database('ServiceLogs')
)`
	assert.Equal(t, expected, result)
}

func TestBuildEntityGroupKQL_EmptyClusters(t *testing.T) {
	_, err := buildEntityGroupKQL("HCPServiceLogsEG", "ServiceLogs", nil)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "no clusters")
}

func TestValidate_EntityGroupNameValidation(t *testing.T) {
	tests := []struct {
		name    string
		eg      string
		wantErr bool
	}{
		{"valid", "HCPServiceLogsEG:ServiceLogs", false},
		{"valid underscore", "My_Group:MyDB", false},
		{"invalid spaces", "foo bar:ServiceLogs", true},
		{"invalid parens", "foo():ServiceLogs", true},
		{"injection attempt", "foo; .drop table:ServiceLogs", true},
		{"empty name", ":ServiceLogs", true},
		{"empty database", "HCPServiceLogsEG:", true},
		{"no colon", "HCPServiceLogsEGServiceLogs", true},
		{"starts with number", "1Group:DB", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := &RawSyncOptions{EntityGroups: []string{tt.eg}}
			_, err := opts.Validate(context.Background())
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestValidate_DuplicateEntityGroupName(t *testing.T) {
	opts := &RawSyncOptions{
		EntityGroups: []string{"EG1:DB1", "EG1:DB2"},
	}
	_, err := opts.Validate(context.Background())
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "duplicate")
}

func TestValidate_EmptyEntityGroups(t *testing.T) {
	opts := &RawSyncOptions{}
	_, err := opts.Validate(context.Background())
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "at least one")
}

func TestValidate_CloudConfigDoesNotMutateGlobal(t *testing.T) {
	// Capture original public cloud services map length
	originalLen := len(cloud.AzurePublic.Services)

	opts := &RawSyncOptions{
		EntityGroups: []string{"EG1:DB1"},
		ARMEndpoint:  "https://custom.arm.endpoint",
		AADAuthority: "https://custom.aad.authority",
	}
	validated, err := opts.Validate(context.Background())
	require.NoError(t, err)

	// Custom config should have the custom endpoints
	assert.Equal(t, "https://custom.aad.authority", validated.cloudConfig.ActiveDirectoryAuthorityHost)

	// Global should NOT be mutated
	assert.Equal(t, originalLen, len(cloud.AzurePublic.Services), "cloud.AzurePublic.Services was mutated")
	assert.Equal(t, "https://login.microsoftonline.com/", cloud.AzurePublic.ActiveDirectoryAuthorityHost, "cloud.AzurePublic.ActiveDirectoryAuthorityHost was mutated")
}

func TestValidate_CloudConfigBothOrNeither(t *testing.T) {
	opts := &RawSyncOptions{
		EntityGroups: []string{"EG1:DB1"},
		ARMEndpoint:  "https://arm.endpoint",
	}
	_, err := opts.Validate(context.Background())
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "both be set")
}

func TestValidate_DatabaseNameRejection(t *testing.T) {
	tests := []struct {
		name    string
		eg      string
		wantErr bool
	}{
		{"valid db", "EG:ServiceLogs", false},
		{"valid db with hyphen", "EG:Hosted-Control-Plane", false},
		{"db with quotes", "EG:foo'bar", true},
		{"db with semicolon", "EG:foo;drop", true},
		{"db with spaces", "EG:foo bar", true},
		{"db with parens", "EG:foo()", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := &RawSyncOptions{EntityGroups: []string{tt.eg}}
			_, err := opts.Validate(context.Background())
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestValidate_EnvironmentValidation(t *testing.T) {
	tests := []struct {
		name    string
		env     string
		wantErr bool
	}{
		{"empty is allowed (legacy cross-env)", "", false},
		{"int", "int", false},
		{"stg", "stg", false},
		{"prod", "prod", false},
		{"with hyphen and underscore", "us-gov_1", false},
		{"with quote", "int'", true},
		{"with space", "in t", true},
		{"with semicolon", "int;drop", true},
		{"with bracket", "tags['x']", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := &RawSyncOptions{
				EntityGroups: []string{"EG:ServiceLogs"},
				Environment:  tt.env,
			}
			_, err := opts.Validate(context.Background())
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestSelectClustersForEnvironment(t *testing.T) {
	int1 := kustoazure.KustoCluster{Name: "hcp-int-a", Location: "eastus", URI: "https://hcp-int-a.eastus.kusto.windows.net", Environment: "int"}
	int2 := kustoazure.KustoCluster{Name: "hcp-int-b", Location: "westus", URI: "https://hcp-int-b.westus.kusto.windows.net", Environment: "INT"}
	stg1 := kustoazure.KustoCluster{Name: "hcp-stg-a", Location: "eastus", URI: "https://hcp-stg-a.eastus.kusto.windows.net", Environment: "stg"}

	t.Run("empty environment returns all unchanged", func(t *testing.T) {
		untagged := kustoazure.KustoCluster{Name: "hcp-untagged", Location: "eastus", URI: "https://hcp-untagged.eastus.kusto.windows.net"}
		all := []kustoazure.KustoCluster{int1, stg1, untagged}
		got, err := selectClustersForEnvironment(all, "", "aroHCPEnvironment")
		assert.NoError(t, err)
		assert.Equal(t, all, got)
	})

	t.Run("filters case-insensitively to the target environment", func(t *testing.T) {
		got, err := selectClustersForEnvironment([]kustoazure.KustoCluster{int1, int2, stg1}, "int", "aroHCPEnvironment")
		assert.NoError(t, err)
		assert.Equal(t, []kustoazure.KustoCluster{int1, int2}, got)
	})

	t.Run("fails closed when a cluster is missing the aroHCPEnvironment tag", func(t *testing.T) {
		untagged := kustoazure.KustoCluster{Name: "hcp-new", Location: "eastus", URI: "https://hcp-new.eastus.kusto.windows.net"}
		_, err := selectClustersForEnvironment([]kustoazure.KustoCluster{int1, untagged}, "int", "aroHCPEnvironment")
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "hcp-new")
		assert.Contains(t, err.Error(), "aroHCPEnvironment")
	})

	t.Run("fails closed when a cluster has an invalid tag value", func(t *testing.T) {
		bad := kustoazure.KustoCluster{Name: "hcp-bad", Location: "eastus", URI: "https://hcp-bad.eastus.kusto.windows.net", Environment: "int prod"}
		_, err := selectClustersForEnvironment([]kustoazure.KustoCluster{int1, bad}, "int", "aroHCPEnvironment")
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "hcp-bad")
	})

	t.Run("returns empty when fully tagged but none match the target", func(t *testing.T) {
		got, err := selectClustersForEnvironment([]kustoazure.KustoCluster{stg1}, "int", "aroHCPEnvironment")
		assert.NoError(t, err)
		assert.Empty(t, got)
	})
}

func TestValidate_TargetScope(t *testing.T) {
	tests := []struct {
		name    string
		sub     string
		rg      string
		wantErr string
	}{
		{name: "unset writes to every cluster"},
		{name: "subscription and resource group", sub: targetSubscription, rg: "kusto-a"},
		{name: "subscription only", sub: targetSubscription, wantErr: "must both be set"},
		{name: "resource group only", rg: "kusto-a", wantErr: "must both be set"},
		{name: "resource group with quote", sub: targetSubscription, rg: "kusto-a' or '1'=='1", wantErr: "invalid resource group name"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := &RawSyncOptions{
				EntityGroups:         []string{"EG:ServiceLogs"},
				TargetSubscriptionID: tt.sub,
				TargetResourceGroup:  tt.rg,
			}
			_, err := opts.Validate(context.Background())
			if tt.wantErr != "" {
				assert.ErrorContains(t, err, tt.wantErr)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestSelectTargetClusters(t *testing.T) {
	local := clusterIn(targetSubscription, "kusto-a", "hcp-a")
	remote := clusterIn(targetSubscription, "kusto-b", "hcp-b")
	sameGroupOtherSubscription := clusterIn(otherSubscription, "kusto-a", "hcp-c")

	got, err := selectTargetClusters([]kustoazure.KustoCluster{local, remote, sameGroupOtherSubscription}, strings.ToUpper(targetSubscription), "KUSTO-A")
	require.NoError(t, err)
	assert.Equal(t, []kustoazure.KustoCluster{local}, got)

	_, err = selectTargetClusters([]kustoazure.KustoCluster{{Name: "hcp-bad", ID: "not-a-resource-id"}}, targetSubscription, "kusto-a")
	assert.ErrorContains(t, err, "hcp-bad")
}

// syncOptions returns validated options for the int environment that write
// only to resource group kusto-c; mutate adjusts them before validation.
func syncOptions(t *testing.T, mutate func(*RawSyncOptions)) *ValidatedSyncOptions {
	t.Helper()
	raw := DefaultSyncOptions()
	raw.EntityGroups = []string{"EG:ServiceLogs"}
	raw.Environment = "int"
	raw.TargetSubscriptionID = targetSubscription
	raw.TargetResourceGroup = "kusto-c"
	if mutate != nil {
		mutate(raw)
	}
	validated, err := raw.Validate(context.Background())
	require.NoError(t, err)
	return validated
}

func TestResolveTargetClusters(t *testing.T) {
	members := []kustoazure.KustoCluster{
		clusterIn(targetSubscription, "kusto-a", "hcp-a"),
		clusterIn(targetSubscription, "kusto-b", "hcp-b"),
	}

	t.Run("targets only the member in the target resource group", func(t *testing.T) {
		lister := &fakeResourceGroupLister{}
		opts := syncOptions(t, func(o *RawSyncOptions) { o.TargetResourceGroup = "kusto-b" })
		got, err := opts.resolveTargetClusters(context.Background(), lister, members)
		require.NoError(t, err)
		assert.Equal(t, []kustoazure.KustoCluster{members[1]}, got)
		assert.Zero(t, lister.calls, "no lookup is needed when a member is in the target resource group")
	})

	// inScope is a provisioned cluster that discovery selects for the int
	// environment; each case changes one property.
	inScope := kustoazure.ResourceGroupCluster{Name: "hcp-c", ProvisioningState: "Succeeded", SelectionTag: "logs", Environment: "int"}
	found := func(mutate func(*kustoazure.ResourceGroupCluster)) *fakeResourceGroupLister {
		c := inScope
		mutate(&c)
		return &fakeResourceGroupLister{clusters: []kustoazure.ResourceGroupCluster{c}}
	}
	usGeography := func(o *RawSyncOptions) { o.TagKey, o.TagValue = "aroHCPGeoShortId", "us" }

	for _, tt := range []struct {
		name   string
		mutate func(*RawSyncOptions)
		lister *fakeResourceGroupLister
		// wantError is empty when the cluster is outside the discovery scope,
		// so nothing is written.
		wantError []string
	}{
		{
			name:      "no cluster indexed in the target resource group",
			lister:    &fakeResourceGroupLister{},
			wantError: []string{targetNotReady, `no Kusto cluster found in resource group "kusto-c"`},
		},
		{
			name:      "cluster still provisioning",
			lister:    found(func(c *kustoazure.ResourceGroupCluster) { c.ProvisioningState = "Updating" }),
			wantError: []string{targetNotReady, `hcp-c (provisioning state "Updating")`},
		},
		{
			name:      "cluster in scope that discovery missed",
			lister:    found(func(*kustoazure.ResourceGroupCluster) {}),
			wantError: []string{targetNotReady, "hcp-c (within the discovery scope but not yet discovered)"},
		},
		{
			name:      "cluster in the selected geography, compared case-insensitively",
			mutate:    usGeography,
			lister:    found(func(c *kustoazure.ResourceGroupCluster) { c.SelectionTag = "US" }),
			wantError: []string{targetNotReady, "hcp-c (within the discovery scope but not yet discovered)"},
		},
		{
			name:      "cluster missing its environment tag",
			lister:    found(func(c *kustoazure.ResourceGroupCluster) { c.Environment = "" }),
			wantError: []string{targetNotReady, "hcp-c (missing a valid aroHCPEnvironment tag)"},
		},
		{
			name:   "cluster without the selection tag",
			lister: found(func(c *kustoazure.ResourceGroupCluster) { c.SelectionTag = "" }),
		},
		{
			name:   "cluster outside the selected geography",
			mutate: usGeography,
			lister: found(func(c *kustoazure.ResourceGroupCluster) { c.SelectionTag = "uk" }),
		},
		{
			name:   "cluster in another environment",
			lister: found(func(c *kustoazure.ResourceGroupCluster) { c.Environment = "stg" }),
		},
		{
			name:      "lookup fails",
			lister:    &fakeResourceGroupLister{err: errors.New("throttled")},
			wantError: []string{`failed to list Kusto clusters in target resource group "kusto-c"`, "throttled"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := syncOptions(t, tt.mutate).resolveTargetClusters(context.Background(), tt.lister, members)
			if len(tt.wantError) == 0 {
				require.NoError(t, err)
				assert.Empty(t, got)
				return
			}
			require.Error(t, err)
			for _, want := range tt.wantError {
				assert.Contains(t, err.Error(), want)
			}
		})
	}
}

func TestSelectSyncClusters(t *testing.T) {
	untargeted := func(o *RawSyncOptions) { o.TargetSubscriptionID, o.TargetResourceGroup = "", "" }

	t.Run("untargeted run writes to every member", func(t *testing.T) {
		discovered := []kustoazure.KustoCluster{clusterIn(targetSubscription, "kusto-a", "hcp-a"), clusterIn(targetSubscription, "kusto-b", "hcp-b")}
		for i := range discovered {
			discovered[i].Environment = "int"
		}
		members, targets, err := syncOptions(t, untargeted).selectSyncClusters(context.Background(), &fakeResourceGroupLister{}, discovered)
		require.NoError(t, err)
		assert.Equal(t, discovered, members)
		assert.Equal(t, discovered, targets)
	})

	t.Run("untargeted run without members fails", func(t *testing.T) {
		_, _, err := syncOptions(t, untargeted).selectSyncClusters(context.Background(), &fakeResourceGroupLister{}, nil)
		assert.ErrorContains(t, err, "no Kusto clusters found")
	})

	t.Run("targeted run without members reports its cluster as not ready", func(t *testing.T) {
		_, _, err := syncOptions(t, nil).selectSyncClusters(context.Background(), &fakeResourceGroupLister{}, nil)
		assert.ErrorContains(t, err, targetNotReady)
	})

	t.Run("targeted run without members is a no-op when its cluster is out of scope", func(t *testing.T) {
		lister := &fakeResourceGroupLister{clusters: []kustoazure.ResourceGroupCluster{{Name: "hcp-c", ProvisioningState: "Succeeded"}}}
		members, targets, err := syncOptions(t, nil).selectSyncClusters(context.Background(), lister, nil)
		require.NoError(t, err)
		assert.Empty(t, members)
		assert.Empty(t, targets)
	})
}

func TestExecute_WithoutTargetsWritesNothing(t *testing.T) {
	for name, members := range map[string][]kustoazure.KustoCluster{
		"with members":    {clusterIn(targetSubscription, "kusto-a", "hcp-a")},
		"without members": nil,
	} {
		t.Run(name, func(t *testing.T) {
			completed := &CompletedSyncOptions{
				validatedSyncOptions: &validatedSyncOptions{
					RawSyncOptions: &RawSyncOptions{},
					entityGroups:   []entityGroup{{name: "EG", database: "ServiceLogs"}},
				},
				clusters: members,
			}

			// Without targets no KQL is built and no Kusto client is created,
			// either of which would fail here.
			assert.NoError(t, completed.execute(context.Background()))
		})
	}
}

func TestNormalizeEndpoint(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{"bare hostname", "management.azure.com", "https://management.azure.com", false},
		{"full https URL", "https://management.azure.com", "https://management.azure.com", false},
		{"http rejected", "http://insecure.endpoint", "", true},
		{"strips path", "https://management.azure.com/foo", "https://management.azure.com", false},
		{"strips query", "https://management.azure.com?bar=baz", "https://management.azure.com", false},
		{"empty", "", "", true},
		{"whitespace only", "   ", "", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := normalizeEndpoint(tt.input)
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.want, got)
			}
		})
	}
}
