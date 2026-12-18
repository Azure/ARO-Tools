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
	"io"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/testr"
	"github.com/spf13/cobra"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/cloud"
)

func testOptions() *RawOptions {
	opts := DefaultOptions()
	opts.SubscriptionID = "test-subscription"
	return opts
}

func TestMatches(t *testing.T) {
	opts := completedTestOptions(t, testOptions(), testr.New(t), nil)
	for _, tc := range []struct {
		name, principalType, email, tenantID, tenantName, fqn string
		want                                                  bool
	}{
		{name: "email", principalType: "User", email: "person@ame.gbl", want: true},
		{name: "case insensitive email", principalType: "User", email: "PERSON@AME.GBL", want: true},
		{name: "tenant ID", principalType: "User", tenantID: strings.ToUpper(opts.TenantID), want: true},
		{name: "tenant name", principalType: "User", tenantName: "ms azure cloud", want: true},
		{name: "FQN", principalType: "User", fqn: "aaduser=object-id;" + strings.ToUpper(opts.TenantID), want: true},
		{name: "email is an independent signal", principalType: "User", email: "person@ame.gbl", tenantID: "other", want: true},
		{name: "non AME user", principalType: "User", email: "person@example.com", tenantID: "other"},
		{name: "domain suffix lookalike", principalType: "User", email: "person@notame.gbl"},
		{name: "domain prefix lookalike", principalType: "User", email: "person@ame.gbl.example.com"},
		{name: "subdomain", principalType: "User", email: "person@sub.ame.gbl"},
		{name: "bare domain", principalType: "User", email: "ame.gbl"},
		{name: "FQN requires separator", principalType: "User", fqn: "aaduser=object-id" + opts.TenantID},
		{name: "FQN requires exact suffix", principalType: "User", fqn: "aaduser=object-id;" + opts.TenantID + "extra"},
		{name: "missing metadata", principalType: "User"},
		{name: "unknown type", principalType: "Unknown", email: "person@ame.gbl"},
		{name: "missing type", email: "person@ame.gbl"},
		{name: "AME group preserved", principalType: "Group", tenantID: opts.TenantID},
		{name: "AME app preserved", principalType: "App", tenantID: opts.TenantID},
		{name: "AME MSI preserved", principalType: "App", tenantName: opts.TenantName, fqn: "aadapp=msi-id;" + opts.TenantID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := opts.matches(tc.principalType, tc.email, tc.tenantID, tc.tenantName, tc.fqn); got != tc.want {
				t.Fatalf("matches() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCustomFilters(t *testing.T) {
	raw := testOptions()
	raw.IncludeTypes = []string{"Group", "App"}
	raw.EmailDomain = "example.com"
	raw.TenantID = "11111111-2222-3333-4444-555555555555"
	raw.TenantName = "Other Tenant"
	opts := completedTestOptions(t, raw, testr.New(t), nil)
	for _, principalType := range opts.IncludeTypes {
		if !opts.matches(principalType, "", opts.TenantID, "", "") ||
			!opts.matches(principalType, "", "", "other tenant", "") ||
			!opts.matches(principalType, "group@EXAMPLE.COM", "", "", "") {
			t.Fatalf("custom filters should match %s", principalType)
		}
		if opts.matches(principalType, "someone@ame.gbl", "33e01921-4d64-4f8c-a055-5bdaffd5e33d", "MS Azure Cloud", "") {
			t.Fatal("custom filters must replace, not extend, the AME defaults")
		}
	}
	if opts.matches("User", "user@example.com", opts.TenantID, opts.TenantName, "") {
		t.Fatal("a user must not match when only Group and App are selected")
	}
}

func TestValidation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*RawOptions)
	}{
		{"missing subscription", func(o *RawOptions) { o.SubscriptionID = "" }},
		{"whitespace subscription", func(o *RawOptions) { o.SubscriptionID = " " }},
		{"subscription traversal", func(o *RawOptions) { o.SubscriptionID = "../other" }},
		{"whitespace domain", func(o *RawOptions) { o.EmailDomain = " " }},
		{"wildcard domain", func(o *RawOptions) { o.EmailDomain = "*.gbl" }},
		{"domain with at sign", func(o *RawOptions) { o.EmailDomain = "@ame.gbl" }},
		{"malformed domain", func(o *RawOptions) { o.EmailDomain = "ame..gbl" }},
		{"whitespace tenant", func(o *RawOptions) { o.TenantID = " " }},
		{"invalid tenant", func(o *RawOptions) { o.TenantID = "tenant.*" }},
		{"empty tenant name", func(o *RawOptions) { o.TenantName = " " }},
		{"empty types", func(o *RawOptions) { o.IncludeTypes = nil }},
		{"unknown type", func(o *RawOptions) { o.IncludeTypes = []string{"MSI"} }},
		{"duplicate type", func(o *RawOptions) { o.IncludeTypes = []string{"User", "User"} }},
		{"zero timeout", func(o *RawOptions) { o.Timeout = 0 }},
		{"negative timeout", func(o *RawOptions) { o.Timeout = -time.Second }},
		{"unknown cloud", func(o *RawOptions) { o.Cloud = "unknown" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := testOptions()
			tc.mutate(opts)
			if _, err := opts.Validate(); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
	for _, tc := range []struct {
		name string
		want cloud.Configuration
	}{
		{"public", cloud.AzurePublic},
		{"dev", cloud.AzurePublic},
		{"ff", cloud.AzureGovernment},
		{"mc", cloud.AzureChina},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := testOptions()
			opts.Cloud = tc.name
			validated, err := opts.Validate()
			if err != nil {
				t.Fatal(err)
			}
			completed, err := validated.cloudOptions.Complete()
			if err != nil {
				t.Fatal(err)
			}
			got := completed.Configuration
			if got.ActiveDirectoryAuthorityHost != tc.want.ActiveDirectoryAuthorityHost || got.Services[cloud.ResourceManager] != tc.want.Services[cloud.ResourceManager] {
				t.Fatalf("unexpected cloud configuration: %+v", got)
			}
		})
	}
}

func TestCommandFlags(t *testing.T) {
	cmd, err := NewCleanPermissionsCommand()
	if err != nil {
		t.Fatal(err)
	}
	if cmd.Use != "clean-permissions" {
		t.Fatalf("unexpected command name %q", cmd.Use)
	}
	if execute, err := cmd.Flags().GetBool("execute"); err != nil || execute {
		t.Fatalf("must default to dry-run, execute=%v error=%v", execute, err)
	}
	if types, err := cmd.Flags().GetStringSlice("include-types"); err != nil || !slices.Equal(types, []string{"User"}) {
		t.Fatalf("must default to users, types=%v error=%v", types, err)
	}
	if err := cmd.ParseFlags([]string{"--include-types=Group", "--include-types=App", "--execute"}); err != nil {
		t.Fatal(err)
	}
	if types, err := cmd.Flags().GetStringSlice("include-types"); err != nil || !slices.Equal(types, []string{"Group", "App"}) {
		t.Fatalf("explicit types must replace User default, got %v, error=%v", types, err)
	}
	for _, args := range [][]string{
		{}, {"unexpected-positional"}, {"--subscription-id=test", "--include-types=*"},
		{"--subscription-id=test", "--timeout=0s"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			t.Setenv("AZURE_TOKEN_CREDENTIALS", "invalid-test-credential")
			cmd, err := NewCleanPermissionsCommand()
			if err != nil {
				t.Fatal(err)
			}
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			cmd.SetArgs(args)
			ctx := logr.NewContext(t.Context(), testr.New(t))
			if err := cmd.ExecuteContext(ctx); err == nil || strings.Contains(err.Error(), "credential") || strings.Contains(err.Error(), "logger") {
				t.Fatalf("expected argument/validation error, got %v", err)
			}
		})
	}
}

func TestBindOptions(t *testing.T) {
	opts := testOptions()
	opts.Execute = true
	wantDefaults := *opts
	cmd := &cobra.Command{}
	if err := BindOptions(opts, cmd); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*opts, wantDefaults) {
		t.Fatalf("binding changed the supplied defaults: got %+v, want %+v", *opts, wantDefaults)
	}
	if err := cmd.ParseFlags([]string{
		"--subscription-id=other-subscription", "--cloud=ff", "--execute=false",
		"--include-types=Group,App", "--email-domain=example.com",
		"--tenant-id=11111111-2222-3333-4444-555555555555", "--tenant-name=Other Tenant",
		"--timeout=2m",
	}); err != nil {
		t.Fatal(err)
	}
	want := RawOptions{
		SubscriptionID: "other-subscription",
		Cloud:          "ff",
		Execute:        false,
		IncludeTypes:   []string{"Group", "App"},
		EmailDomain:    "example.com",
		TenantID:       "11111111-2222-3333-4444-555555555555",
		TenantName:     "Other Tenant",
		Timeout:        2 * time.Minute,
	}
	if !reflect.DeepEqual(*opts, want) {
		t.Fatalf("parsed flags did not update options: got %+v, want %+v", *opts, want)
	}
}

func TestMissingLoggerFailsBeforeAzureAccess(t *testing.T) {
	t.Setenv("AZURE_TOKEN_CREDENTIALS", "invalid-test-credential")
	for _, tc := range []struct {
		name string
		ctx  context.Context
	}{
		{name: "absent", ctx: t.Context()},
		{name: "zero logger", ctx: logr.NewContext(t.Context(), logr.Logger{})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			validated, err := testOptions().Validate()
			if err != nil {
				t.Fatal(err)
			}
			if completed, err := validated.Complete(tc.ctx); completed != nil || err == nil || !strings.Contains(err.Error(), "logger") {
				t.Fatalf("expected completion to reject a missing logger, got options=%v err=%v", completed, err)
			}
			if err := testOptions().Run(tc.ctx); err == nil || !strings.Contains(err.Error(), "logger") || strings.Contains(err.Error(), "credential") {
				t.Fatalf("expected missing logger error before Azure access, got %v", err)
			}
			cmd, err := NewCleanPermissionsCommand()
			if err != nil {
				t.Fatal(err)
			}
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			cmd.SetArgs([]string{"--subscription-id=test-subscription"})
			if err := cmd.ExecuteContext(tc.ctx); err == nil || !strings.Contains(err.Error(), "logger") || strings.Contains(err.Error(), "credential") {
				t.Fatalf("expected command to propagate missing logger error, got %v", err)
			}
		})
	}
}

func TestCompleteInitializesDependencies(t *testing.T) {
	t.Setenv("AZURE_TOKEN_CREDENTIALS", "AzureCLICredential")
	opts := testOptions()
	validated, err := opts.Validate()
	if err != nil {
		t.Fatal(err)
	}
	logger := testr.New(t)
	completed, err := validated.Complete(logr.NewContext(t.Context(), logger))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(completed.RawOptions, *validated.RawOptions) {
		t.Fatalf("completion changed configuration: got %+v, want %+v", completed.RawOptions, *validated.RawOptions)
	}
	if completed.clients == nil || completed.logger.GetSink() != logger.GetSink() {
		t.Fatal("completion must store the initialized clients and supplied logger")
	}
}

func TestValidationDoesNotCreateCredentials(t *testing.T) {
	// Force DefaultAzureCredential instead of the GitHub Actions override.
	t.Setenv("GITHUB_ACTIONS", "")
	if err := os.Unsetenv("GITHUB_ACTIONS"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AZURE_TOKEN_CREDENTIALS", "invalid-test-credential")
	opts := testOptions()
	validated, err := opts.Validate()
	if err != nil {
		t.Fatalf("validation must not initialize credentials: %v", err)
	}
	ctx := logr.NewContext(t.Context(), testr.New(t))
	if completed, err := validated.Complete(ctx); completed != nil || err == nil || !strings.Contains(err.Error(), "create Azure credential") {
		t.Fatalf("expected completion to fail creating credentials: options=%v err=%v", completed, err)
	}
	if err := opts.Run(ctx); err == nil || !strings.Contains(err.Error(), "completion failed") {
		t.Fatalf("expected Run to identify the failing lifecycle stage, got %v", err)
	}
}
