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
	"reflect"
	"testing"

	"github.com/go-logr/logr/testr"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/kusto/armkusto/v2"
)

func TestFilterAssignments(t *testing.T) {
	assignments := planTestAssignments()
	defaults := completedTestOptions(t, testOptions(), testr.New(t), nil).RawOptions
	for _, tc := range []struct {
		name  string
		opts  RawOptions
		input []*armkusto.ClusterPrincipalAssignment
		want  []*armkusto.ClusterPrincipalAssignment
	}{
		{name: "nil", opts: defaults},
		{name: "empty", opts: defaults, input: []*armkusto.ClusterPrincipalAssignment{}},
		{name: "unmatched", opts: defaults, input: assignments[:1]},
		{
			name: "default users match any AME signal", opts: defaults, input: assignments,
			want: []*armkusto.ClusterPrincipalAssignment{assignments[1], assignments[3], assignments[5]},
		},
		{
			name: "explicit groups and apps", input: assignments,
			opts: RawOptions{IncludeTypes: []string{"Group", "App"}, EmailDomain: defaults.EmailDomain, TenantID: defaults.TenantID, TenantName: defaults.TenantName},
			want: []*armkusto.ClusterPrincipalAssignment{assignments[2], assignments[4]},
		},
		{
			name: "custom filters replace AME defaults", input: assignments,
			opts: RawOptions{IncludeTypes: []string{"User"}, EmailDomain: "example.com", TenantID: "11111111-2222-3333-4444-555555555555", TenantName: "Custom Tenant"},
			want: []*armkusto.ClusterPrincipalAssignment{assignments[6], assignments[7], assignments[8]},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := &CompletedOptions{completedOptions: &completedOptions{RawOptions: tc.opts}}
			for range 2 {
				if got := filterAssignments(opts, tc.input); !reflect.DeepEqual(got, tc.want) {
					t.Fatalf("filterAssignments() = %+v, want %+v", got, tc.want)
				}
				if !reflect.DeepEqual(assignments, planTestAssignments()) {
					t.Fatal("filterAssignments() mutated the input")
				}
			}
		})
	}
}

func TestFilterPrincipals(t *testing.T) {
	principals := planTestPrincipals()
	defaults := completedTestOptions(t, testOptions(), testr.New(t), nil).RawOptions
	for _, tc := range []struct {
		name  string
		opts  RawOptions
		input []*armkusto.DatabasePrincipal
		want  []*armkusto.DatabasePrincipal
	}{
		{name: "nil", opts: defaults},
		{name: "empty", opts: defaults, input: []*armkusto.DatabasePrincipal{}},
		{name: "unmatched", opts: defaults, input: principals[:1]},
		{
			name: "default users match any AME signal and retain each role", opts: defaults, input: principals,
			want: []*armkusto.DatabasePrincipal{principals[1], principals[3], principals[5], principals[9]},
		},
		{
			name: "explicit groups and apps", input: principals,
			opts: RawOptions{IncludeTypes: []string{"Group", "App"}, EmailDomain: defaults.EmailDomain, TenantID: defaults.TenantID, TenantName: defaults.TenantName},
			want: []*armkusto.DatabasePrincipal{principals[2], principals[4]},
		},
		{
			name: "custom filters replace AME defaults", input: principals,
			opts: RawOptions{IncludeTypes: []string{"User"}, EmailDomain: "example.com", TenantID: "11111111-2222-3333-4444-555555555555", TenantName: "Custom Tenant"},
			want: []*armkusto.DatabasePrincipal{principals[6], principals[7], principals[8]},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := &CompletedOptions{completedOptions: &completedOptions{RawOptions: tc.opts}}
			for range 2 {
				if got := filterPrincipals(opts, tc.input); !reflect.DeepEqual(got, tc.want) {
					t.Fatalf("filterPrincipals() = %+v, want %+v", got, tc.want)
				}
				if !reflect.DeepEqual(principals, planTestPrincipals()) {
					t.Fatal("filterPrincipals() mutated the input")
				}
			}
		})
	}
}

func TestFilterPermissions(t *testing.T) {
	// Regenerate the baseline so shared pointers cannot hide input mutations.
	permissions := func() []clusterPermissions {
		assignments, principals := planTestAssignments(), planTestPrincipals()
		return []clusterPermissions{
			{cluster: clusterScope{resourceGroup: "rg-empty", name: "empty"}},
			{
				cluster: clusterScope{resourceGroup: "rg-z", name: "shared-name"}, assignments: assignments,
				databases: []databasePermissions{
					{name: "empty"},
					{name: "unmatched", principals: principals[:1]},
					{name: "db-z", principals: principals},
					{name: "db-a", principals: principals[1:2]},
				},
			},
			{
				cluster: clusterScope{resourceGroup: "rg-other", name: "unmatched"}, assignments: assignments[:1],
				databases: []databasePermissions{{name: "unmatched", principals: principals[:1]}},
			},
			{
				cluster: clusterScope{resourceGroup: "rg-a", name: "shared-name"}, assignments: assignments[:2],
				databases: []databasePermissions{{name: "empty", principals: []*armkusto.DatabasePrincipal{}}},
			},
			{
				cluster:   clusterScope{resourceGroup: "rg-z", name: "database-only"},
				databases: []databasePermissions{{name: "db-z", principals: principals[:2]}},
			},
		}
	}
	assignments, principals := planTestAssignments(), planTestPrincipals()
	defaults := completedTestOptions(t, testOptions(), testr.New(t), nil).RawOptions
	for _, tc := range []struct {
		name      string
		opts      RawOptions
		want      []clusterPermissions
		wantCount int
	}{
		{
			name: "default preserves scopes roles and order", opts: defaults, wantCount: 10,
			want: []clusterPermissions{
				{
					cluster:     clusterScope{resourceGroup: "rg-z", name: "shared-name"},
					assignments: []*armkusto.ClusterPrincipalAssignment{assignments[1], assignments[3], assignments[5]},
					databases: []databasePermissions{
						{name: "db-z", principals: []*armkusto.DatabasePrincipal{principals[1], principals[3], principals[5], principals[9]}},
						{name: "db-a", principals: []*armkusto.DatabasePrincipal{principals[1]}},
					},
				},
				{
					cluster:     clusterScope{resourceGroup: "rg-a", name: "shared-name"},
					assignments: []*armkusto.ClusterPrincipalAssignment{assignments[1]},
				},
				{
					cluster:   clusterScope{resourceGroup: "rg-z", name: "database-only"},
					databases: []databasePermissions{{name: "db-z", principals: []*armkusto.DatabasePrincipal{principals[1]}}},
				},
			},
		},
		{
			name: "explicit groups and apps", wantCount: 4,
			opts: RawOptions{IncludeTypes: []string{"Group", "App"}, EmailDomain: defaults.EmailDomain, TenantID: defaults.TenantID, TenantName: defaults.TenantName},
			want: []clusterPermissions{{
				cluster:     clusterScope{resourceGroup: "rg-z", name: "shared-name"},
				assignments: []*armkusto.ClusterPrincipalAssignment{assignments[2], assignments[4]},
				databases:   []databasePermissions{{name: "db-z", principals: []*armkusto.DatabasePrincipal{principals[2], principals[4]}}},
			}},
		},
		{
			name: "custom tenant and domain", wantCount: 6,
			opts: RawOptions{IncludeTypes: []string{"User"}, EmailDomain: "example.com", TenantID: "11111111-2222-3333-4444-555555555555", TenantName: "Custom Tenant"},
			want: []clusterPermissions{{
				cluster:     clusterScope{resourceGroup: "rg-z", name: "shared-name"},
				assignments: []*armkusto.ClusterPrincipalAssignment{assignments[6], assignments[7], assignments[8]},
				databases:   []databasePermissions{{name: "db-z", principals: []*armkusto.DatabasePrincipal{principals[6], principals[7], principals[8]}}},
			}},
		},
		{
			name: "no matching scopes",
			opts: RawOptions{IncludeTypes: []string{"User"}, EmailDomain: "unused.test", TenantID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", TenantName: "Unused Tenant"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := permissions()
			opts := &CompletedOptions{completedOptions: &completedOptions{RawOptions: tc.opts}}
			for range 2 {
				got := filterPermissions(opts, input)
				if !reflect.DeepEqual(got, tc.want) {
					t.Fatalf("filterPermissions() = %+v, want %+v", got, tc.want)
				}
				if count := countPermissions(got); count != tc.wantCount {
					t.Fatalf("countPermissions(plan) = %d, want %d", count, tc.wantCount)
				}
				if !reflect.DeepEqual(input, permissions()) {
					t.Fatal("filterPermissions() mutated the input")
				}
			}
		})
	}
	for _, tc := range []struct {
		name  string
		input []clusterPermissions
	}{
		{name: "nil"},
		{name: "empty", input: []clusterPermissions{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := &CompletedOptions{completedOptions: &completedOptions{RawOptions: defaults}}
			if got := filterPermissions(opts, tc.input); len(got) != 0 {
				t.Fatalf("filterPermissions() = %+v, want no permissions", got)
			}
		})
	}
}

func TestCountPermissions(t *testing.T) {
	assignments, principals := planTestAssignments(), planTestPrincipals()
	for _, tc := range []struct {
		name  string
		input []clusterPermissions
		want  int
	}{
		{name: "nil"},
		{name: "empty", input: []clusterPermissions{}},
		{name: "empty scopes", input: []clusterPermissions{{databases: []databasePermissions{{}, {}}}}},
		{name: "assignments only", input: []clusterPermissions{{assignments: assignments[:2]}}, want: 2},
		{
			name: "each role counts separately", want: 2,
			input: []clusterPermissions{{databases: []databasePermissions{{principals: []*armkusto.DatabasePrincipal{principals[1], principals[9]}}}}},
		},
		{
			name: "all clusters and databases without filtering", want: 6,
			input: []clusterPermissions{
				{assignments: assignments[:2], databases: []databasePermissions{{principals: principals[:1]}, {}}},
				{databases: []databasePermissions{{principals: principals[1:3]}, {principals: principals[3:4]}}},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := countPermissions(tc.input); got != tc.want {
				t.Fatalf("countPermissions() = %d, want %d", got, tc.want)
			}
		})
	}
}

func planTestAssignments() []*armkusto.ClusterPrincipalAssignment {
	return []*armkusto.ClusterPrincipalAssignment{
		{
			Name: to.Ptr("unmatched"),
			Properties: &armkusto.ClusterPrincipalProperties{
				PrincipalType: to.Ptr(armkusto.PrincipalTypeUser), PrincipalID: to.Ptr("other@elsewhere.test"),
				Role: to.Ptr(armkusto.ClusterPrincipalRoleAllDatabasesViewer),
			},
		},
		{
			Name: to.Ptr("email-user"),
			Properties: &armkusto.ClusterPrincipalProperties{
				PrincipalType: to.Ptr(armkusto.PrincipalTypeUser), PrincipalID: to.Ptr("person@AME.GBL"),
				Role: to.Ptr(armkusto.ClusterPrincipalRoleAllDatabasesAdmin), TenantName: to.Ptr("Other Tenant"),
			},
		},
		{
			Name: to.Ptr("group"),
			Properties: &armkusto.ClusterPrincipalProperties{
				PrincipalType: to.Ptr(armkusto.PrincipalTypeGroup), PrincipalID: to.Ptr("group-id"),
				Role: to.Ptr(armkusto.ClusterPrincipalRoleAllDatabasesViewer), TenantName: to.Ptr("MS Azure Cloud"),
			},
		},
		{
			Name: to.Ptr("tenant-user"),
			Properties: &armkusto.ClusterPrincipalProperties{
				PrincipalType: to.Ptr(armkusto.PrincipalTypeUser), PrincipalID: to.Ptr("tenant-user-id"),
				Role: to.Ptr(armkusto.ClusterPrincipalRoleAllDatabasesViewer), TenantID: to.Ptr("33E01921-4D64-4F8C-A055-5BDAFFD5E33D"),
			},
		},
		{
			Name: to.Ptr("app"),
			Properties: &armkusto.ClusterPrincipalProperties{
				PrincipalType: to.Ptr(armkusto.PrincipalTypeApp), PrincipalID: to.Ptr("app-id"),
				Role: to.Ptr(armkusto.ClusterPrincipalRoleAllDatabasesAdmin), TenantID: to.Ptr("33e01921-4d64-4f8c-a055-5bdaffd5e33d"),
			},
		},
		{
			Name: to.Ptr("display-tenant-user"),
			Properties: &armkusto.ClusterPrincipalProperties{
				PrincipalType: to.Ptr(armkusto.PrincipalTypeUser), PrincipalID: to.Ptr("display-user-id"),
				Role: to.Ptr(armkusto.ClusterPrincipalRoleAllDatabasesMonitor), TenantName: to.Ptr("ms azure cloud"),
			},
		},
		{
			Name: to.Ptr("custom-email-user"),
			Properties: &armkusto.ClusterPrincipalProperties{
				PrincipalType: to.Ptr(armkusto.PrincipalTypeUser), PrincipalID: to.Ptr("person@EXAMPLE.COM"),
				Role: to.Ptr(armkusto.ClusterPrincipalRoleAllDatabasesAdmin),
			},
		},
		{
			Name: to.Ptr("custom-tenant-user"),
			Properties: &armkusto.ClusterPrincipalProperties{
				PrincipalType: to.Ptr(armkusto.PrincipalTypeUser), PrincipalID: to.Ptr("custom-user-id"),
				Role: to.Ptr(armkusto.ClusterPrincipalRoleAllDatabasesViewer), TenantID: to.Ptr("11111111-2222-3333-4444-555555555555"),
			},
		},
		{
			Name: to.Ptr("custom-display-tenant-user"),
			Properties: &armkusto.ClusterPrincipalProperties{
				PrincipalType: to.Ptr(armkusto.PrincipalTypeUser), PrincipalID: to.Ptr("custom-display-user-id"),
				Role: to.Ptr(armkusto.ClusterPrincipalRoleAllDatabasesMonitor), TenantName: to.Ptr("custom tenant"),
			},
		},
	}
}

func planTestPrincipals() []*armkusto.DatabasePrincipal {
	return []*armkusto.DatabasePrincipal{
		{
			Name: to.Ptr("unmatched"), Type: to.Ptr(armkusto.DatabasePrincipalTypeUser),
			Role: to.Ptr(armkusto.DatabasePrincipalRoleViewer), Email: to.Ptr("other@elsewhere.test"),
		},
		{
			Name: to.Ptr("email-user"), Type: to.Ptr(armkusto.DatabasePrincipalTypeUser),
			Role: to.Ptr(armkusto.DatabasePrincipalRoleAdmin), Email: to.Ptr("person@AME.GBL"),
			Fqn: to.Ptr("aaduser=person;other"), AppID: to.Ptr(""),
		},
		{
			Name: to.Ptr("group"), Type: to.Ptr(armkusto.DatabasePrincipalTypeGroup),
			Role: to.Ptr(armkusto.DatabasePrincipalRoleViewer), TenantName: to.Ptr("MS Azure Cloud"),
		},
		{
			Name: to.Ptr("tenant-user"), Type: to.Ptr(armkusto.DatabasePrincipalTypeUser),
			Role: to.Ptr(armkusto.DatabasePrincipalRoleIngestor), Fqn: to.Ptr("aaduser=tenant-user-id;33E01921-4D64-4F8C-A055-5BDAFFD5E33D"),
		},
		{
			Name: to.Ptr("automation"), Type: to.Ptr(armkusto.DatabasePrincipalTypeApp),
			Role: to.Ptr(armkusto.DatabasePrincipalRoleAdmin), AppID: to.Ptr("automation-app"),
			Fqn: to.Ptr("aadapp=automation-app;33e01921-4d64-4f8c-a055-5bdaffd5e33d"),
		},
		{
			Name: to.Ptr("display-tenant-user"), Type: to.Ptr(armkusto.DatabasePrincipalTypeUser),
			Role: to.Ptr(armkusto.DatabasePrincipalRoleViewer), TenantName: to.Ptr("ms azure cloud"),
		},
		{
			Name: to.Ptr("custom-email-user"), Type: to.Ptr(armkusto.DatabasePrincipalTypeUser),
			Role: to.Ptr(armkusto.DatabasePrincipalRoleAdmin), Email: to.Ptr("person@EXAMPLE.COM"),
		},
		{
			Name: to.Ptr("custom-tenant-user"), Type: to.Ptr(armkusto.DatabasePrincipalTypeUser),
			Role: to.Ptr(armkusto.DatabasePrincipalRoleIngestor), Fqn: to.Ptr("aaduser=custom-user-id;11111111-2222-3333-4444-555555555555"),
		},
		{
			Name: to.Ptr("custom-display-tenant-user"), Type: to.Ptr(armkusto.DatabasePrincipalTypeUser),
			Role: to.Ptr(armkusto.DatabasePrincipalRoleViewer), TenantName: to.Ptr("custom tenant"),
		},
		{
			Name: to.Ptr("email-user"), Type: to.Ptr(armkusto.DatabasePrincipalTypeUser),
			Role: to.Ptr(armkusto.DatabasePrincipalRoleViewer), Email: to.Ptr("person@AME.GBL"),
			Fqn: to.Ptr("aaduser=person;other"), AppID: to.Ptr(""),
		},
	}
}
