package types

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestRequiredInputs(t *testing.T) {
	for _, testCase := range []struct {
		name     string
		input    Step
		expected []StepDependency
	}{
		{
			name: "shell full",
			input: &ShellStep{
				Variables: []Variable{
					{Value: Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step"}}}},
					{Value: Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg2", Step: "step2"}}}},
				},
				ShellIdentity: Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step"}}},
			},
			expected: []StepDependency{
				{ResourceGroup: "rg", Step: "step"},
				{ResourceGroup: "rg2", Step: "step2"},
			},
		},
		{
			name:  "shell empty",
			input: &ShellStep{},
		},
		{
			name: "safefly full",
			input: &SafeFlyStep{
				ShellIdentity: Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step"}}},
			},
			expected: []StepDependency{
				{ResourceGroup: "rg", Step: "step"},
			},
		},
		{
			name:  "safefly empty",
			input: &SafeFlyStep{},
		},
		{
			name: "arm full",
			input: &ARMStep{
				Variables: []Variable{
					{Value: Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step"}}}},
					{Value: Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg2", Step: "step2"}}}},
				},
			},
			expected: []StepDependency{
				{ResourceGroup: "rg", Step: "step"},
				{ResourceGroup: "rg2", Step: "step2"},
			},
		},
		{
			name:  "arm empty",
			input: &ARMStep{},
		},
		{
			name: "delegate full",
			input: &DelegateChildZoneStep{
				ParentZone: Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step"}}},
				ChildZone:  Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg2", Step: "step2"}}},
			},
			expected: []StepDependency{
				{ResourceGroup: "rg", Step: "step"},
				{ResourceGroup: "rg2", Step: "step2"},
			},
		},
		{
			name:  "delegate empty",
			input: &DelegateChildZoneStep{},
		},
		{
			name: "issuer full",
			input: &SetCertificateIssuerStep{
				VaultBaseUrl:   Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step"}}},
				Issuer:         Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step2"}}},
				SecretKeyVault: Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step3"}}},
				SecretName:     Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step3"}}},
				ApplicationId:  Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step4"}}},
			},
			expected: []StepDependency{
				{ResourceGroup: "rg", Step: "step"},
				{ResourceGroup: "rg", Step: "step2"},
				{ResourceGroup: "rg", Step: "step3"},
				{ResourceGroup: "rg", Step: "step4"},
			},
		},
		{
			name:  "issuer empty",
			input: &SetCertificateIssuerStep{},
		},
		{
			name: "cert full",
			input: &CreateCertificateStep{
				VaultBaseUrl:    Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step"}}},
				CertificateName: Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step2"}}},
				ContentType:     Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step3"}}},
				SAN:             Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step4"}}},
				Issuer:          Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step4"}}},
				SecretKeyVault:  Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step5"}}},
				SecretName:      Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step6"}}},
				ApplicationId:   Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step7"}}},
				CommonName:      Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step8"}}},
				Manage:          &Value{ConfigRef: "some.config.manage"},
			},
			expected: []StepDependency{
				{ResourceGroup: "rg", Step: "step"},
				{ResourceGroup: "rg", Step: "step2"},
				{ResourceGroup: "rg", Step: "step3"},
				{ResourceGroup: "rg", Step: "step4"},
				{ResourceGroup: "rg", Step: "step5"},
				{ResourceGroup: "rg", Step: "step6"},
				{ResourceGroup: "rg", Step: "step7"},
				{ResourceGroup: "rg", Step: "step8"},
			},
		},
		{
			name:  "cert empty",
			input: &CreateCertificateStep{},
		},
		{
			name: "rp full",
			input: &ResourceProviderRegistrationStep{
				ResourceProviderNamespaces: Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step"}}},
			},
			expected: []StepDependency{
				{ResourceGroup: "rg", Step: "step"},
			},
		},
		{
			name:  "rp empty",
			input: &ResourceProviderRegistrationStep{},
		},
		{
			name: "image mirror full",
			input: &ImageMirrorStep{
				TargetACR:          Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step"}}},
				SourceRegistry:     Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step2"}}},
				Repository:         Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step3"}}},
				Digest:             Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step4"}}},
				PullSecretKeyVault: Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step1"}}},
				PullSecretName:     Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step1"}}},
				ShellIdentity:      Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step2"}}},
			},
			expected: []StepDependency{
				{ResourceGroup: "rg", Step: "step"},
				{ResourceGroup: "rg", Step: "step1"},
				{ResourceGroup: "rg", Step: "step2"},
				{ResourceGroup: "rg", Step: "step3"},
				{ResourceGroup: "rg", Step: "step4"},
			},
		},
		{
			name:  "image mirror empty",
			input: &ImageMirrorStep{},
		},
		{
			name: "logs full",
			input: &LogsStep{
				RolloutKind:     "FluentBit",
				TypeName:        Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step"}}},
				MdsdConfigFile:  &Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step1"}}},
				SecretKeyVault:  Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step2"}}},
				SecretName:      Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step2"}}},
				Environment:     Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step3"}}},
				AccountName:     Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step3"}}},
				MetricsAccount:  Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step4"}}},
				AdminAlias:      Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step5"}}},
				AdminGroup:      Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step6"}}},
				SubscriptionId:  Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step7"}}},
				Namespace:       Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step8"}}},
				CertSAN:         Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step8"}}},
				CertDescription: Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step9"}}},
				ConfigVersion:   Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step9"}}},
			},
			expected: []StepDependency{
				{ResourceGroup: "rg", Step: "step"},
				{ResourceGroup: "rg", Step: "step1"},
				{ResourceGroup: "rg", Step: "step2"},
				{ResourceGroup: "rg", Step: "step3"},
				{ResourceGroup: "rg", Step: "step4"},
				{ResourceGroup: "rg", Step: "step5"},
				{ResourceGroup: "rg", Step: "step6"},
				{ResourceGroup: "rg", Step: "step7"},
				{ResourceGroup: "rg", Step: "step8"},
				{ResourceGroup: "rg", Step: "step9"},
			},
		},
		{
			name:  "logs empty",
			input: &LogsStep{},
		},
		{
			name: "feature full",
			input: &FeatureRegistrationStep{
				SecretKeyVault: Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step"}}},
				SecretName:     Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step2"}}},
			},
			expected: []StepDependency{
				{ResourceGroup: "rg", Step: "step"},
				{ResourceGroup: "rg", Step: "step2"},
			},
		},
		{
			name:  "feature empty",
			input: &FeatureRegistrationStep{},
		},
		{
			name: "provider full",
			input: &ProviderFeatureRegistrationStep{
				IdentityFrom: Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step"}},
			},
			expected: []StepDependency{
				{ResourceGroup: "rg", Step: "step"},
			},
		},
		{
			name:  "provider empty",
			input: &ProviderFeatureRegistrationStep{},
		},
		{
			name: "ev2 full",
			input: &Ev2RegistrationStep{
				IdentityFrom: Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step"}},
			},
			expected: []StepDependency{
				{ResourceGroup: "rg", Step: "step"},
			},
		},
		{
			name: "secret full",
			input: &SecretSyncStep{
				IdentityFrom: Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step"}},
			},
			expected: []StepDependency{
				{ResourceGroup: "rg", Step: "step"},
			},
		},
		{
			name: "kusto full",
			input: &KustoStep{
				SecretKeyVault:   Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step"}}},
				SecretName:       Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step2"}}},
				ApplicationId:    Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step3"}}},
				ConnectionString: Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step4"}}},
				Command:          Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step6"}}},
			},
			expected: []StepDependency{
				{ResourceGroup: "rg", Step: "step"},
				{ResourceGroup: "rg", Step: "step2"},
				{ResourceGroup: "rg", Step: "step3"},
				{ResourceGroup: "rg", Step: "step4"},
				{ResourceGroup: "rg", Step: "step6"},
			},
		},
		{
			name:  "kusto empty",
			input: &KustoStep{},
		},
		{
			name: "kusto clean permissions full",
			input: &KustoCleanPermissionsStep{
				IdentityFrom: Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "identity"}, Name: "resourceId"},
			},
			expected: []StepDependency{{ResourceGroup: "rg", Step: "identity"}},
		},
		{
			name: "pav2 full",
			input: &Pav2Step{
				SecretKeyVault:             Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step"}}},
				SecretName:                 Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step2"}}},
				StorageAccount:             Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step3"}}},
				SMEEndpointSuffixParameter: Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step"}}},
				SMEAppidParameter:          Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step"}}},
			},
			expected: []StepDependency{
				{ResourceGroup: "rg", Step: "step"},
				{ResourceGroup: "rg", Step: "step2"},
				{ResourceGroup: "rg", Step: "step3"},
			},
		},
		{
			name:  "pav2 empty",
			input: &Pav2Step{},
		},
		{
			name: "runGenevaAction full",
			input: &RunGenevaActionStep{
				SecretKeyVault:  Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step"}}},
				SecretName:      Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step2"}}},
				GAExtensionName: Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step3"}}},
				GAEndpoint:      Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step4"}}},
				GAOperationId:   Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step"}}},
				PayloadProperties: map[string]Value{
					"param1": {Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step5"}}},
				},
			},
			expected: []StepDependency{
				{ResourceGroup: "rg", Step: "step"},
				{ResourceGroup: "rg", Step: "step2"},
				{ResourceGroup: "rg", Step: "step3"},
				{ResourceGroup: "rg", Step: "step4"},
				{ResourceGroup: "rg", Step: "step5"},
			},
		},
		{
			name:  "runGenevaAction empty",
			input: &RunGenevaActionStep{},
		},
		{
			name: "grafana manage full",
			input: &GrafanaManageStep{
				GrafanaName: Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step1"}}},
				Location:    Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step2"}}},
				ADX: &GrafanaADXIntegrations{
					Enabled:          Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step4"}}},
					Environment:      Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step5"}}},
					Geographies:      Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step6"}}},
					Scenario:         Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step7"}}},
					TargetResourceID: Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step8"}}},
				},
				IdentityFrom: Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step3"}},
			},
			expected: []StepDependency{
				{ResourceGroup: "rg", Step: "step1"},
				{ResourceGroup: "rg", Step: "step2"},
				{ResourceGroup: "rg", Step: "step3"},
				{ResourceGroup: "rg", Step: "step4"},
				{ResourceGroup: "rg", Step: "step5"},
				{ResourceGroup: "rg", Step: "step6"},
				{ResourceGroup: "rg", Step: "step7"},
				{ResourceGroup: "rg", Step: "step8"},
			},
		},
		{
			name:  "grafana manage empty",
			input: &GrafanaManageStep{},
			expected: []StepDependency{
				{},
			},
		},
		{
			name: "istio upgrade full",
			input: &IstioUpgradeStep{
				AKSCluster:   Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step1"}}},
				IdentityFrom: Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "step2"}},
			},
			expected: []StepDependency{
				{ResourceGroup: "rg", Step: "step1"},
				{ResourceGroup: "rg", Step: "step2"},
			},
		},
		{
			name:  "istio upgrade empty",
			input: &IstioUpgradeStep{},
		},
		{
			name: "arm stack create",
			input: &ARMStackStep{
				Variables: []Variable{{Name: "v", Value: Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "vars"}}}}},
			},
			expected: []StepDependency{{ResourceGroup: "rg", Step: "vars"}},
		},
		{
			name: "arm stack delete",
			input: &ARMStackStep{
				Operation:                    ARMStackOperationDelete,
				DeploymentStackNameForDelete: &Value{Input: &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "name"}}},
				IdentityFrom:                 &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "identity"}},
			},
			expected: []StepDependency{
				{ResourceGroup: "rg", Step: "identity"},
				{ResourceGroup: "rg", Step: "name"},
			},
		},
		{
			name: "arm stack delete with literal name",
			input: &ARMStackStep{
				Operation:                    ARMStackOperationDelete,
				DeploymentStackNameForDelete: &Value{Value: "Global.singleton.acrs"},
				IdentityFrom:                 &Input{StepDependency: StepDependency{ResourceGroup: "rg", Step: "identity"}},
			},
			expected: []StepDependency{{ResourceGroup: "rg", Step: "identity"}},
		},
		{
			name:  "arm stack empty",
			input: &ARMStackStep{},
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			if diff := cmp.Diff(testCase.expected, testCase.input.RequiredInputs()); diff != "" {
				t.Errorf("required inputs mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestIsWellFormedOverInputs(t *testing.T) {
	for _, testCase := range []struct {
		in       WellFormedChecker
		expected bool
	}{
		{in: &ShellStep{}, expected: false},
		{in: &ShellStep{WorkingDir: "something"}, expected: true},
		{in: &SafeFlyStep{}, expected: false},
		{in: &HelmStep{}, expected: true},
		{in: &ARMStep{}, expected: true},
		{in: &ARMStackStep{}, expected: true},
		{in: &DelegateChildZoneStep{}, expected: true},
		{in: &SetCertificateIssuerStep{}, expected: true},
		{in: &CreateCertificateStep{}, expected: true},
		{in: &ResourceProviderRegistrationStep{}, expected: true},
		{in: &ImageMirrorStep{}, expected: true},
		{in: &ImageMirrorStep{CopyFrom: "oci-layout", ADOProject: "project", ArtifactName: "artifact", BuildID: "buildId"}, expected: true},
		{in: &ImageMirrorStep{PublicSource: true}, expected: true},
		{in: &LogsStep{}, expected: true},
		{in: &FeatureRegistrationStep{}, expected: true},
		{in: &ProviderFeatureRegistrationStep{}, expected: true},
		{in: &Ev2RegistrationStep{}, expected: true},
		{in: &SecretSyncStep{}, expected: true},
		{in: &KustoStep{}, expected: true},
		{in: &Pav2Step{}, expected: true},
		{in: &RunGenevaActionStep{}, expected: true},
		{in: &PublishGenevaActionStep{}, expected: true},
		{in: &GenevaHealthStep{}, expected: true},
		{in: &GrafanaManageStep{}, expected: true},
		{in: &KustoEntityGroupsStep{}, expected: true},
		{in: &KustoCleanPermissionsStep{}, expected: true},
		{in: &GenericStep{}, expected: false},
		{in: &GenericValidationStep{}, expected: false},
		{in: &ShellValidationStep{}, expected: false},
	} {
		t.Run(fmt.Sprintf("%T", testCase.in)[1:], func(t *testing.T) {
			if got, expected := testCase.in.IsWellFormedOverInputs(), testCase.expected; got != expected {
				t.Errorf("IsWellFormedOverInputs() = %v, want %v", got, testCase.expected)
			}
		})
	}
}

func TestGrafanaDatasourcesStepNoBooleanFields(t *testing.T) {
	rt := reflect.TypeOf(GrafanaDatasourcesStep{})
	for i := 0; i < rt.NumField(); i++ {
		field := rt.Field(i)
		if field.Type.Kind() == reflect.Bool {
			t.Errorf("field %q has type bool, use string instead", field.Name)
		}
	}
}

func TestKustoCleanPermissionsStepRoundTrip(t *testing.T) {
	meta := StepMeta{Name: "cleanup", Action: StepActionKustoCleanPermissions}
	identity := Input{StepDependency: StepDependency{ResourceGroup: "global", Step: "output"}, Name: "identity"}
	for _, tc := range []struct {
		name     string
		content  string
		expected KustoCleanPermissionsStep
	}{
		{
			name: "minimal leaves defaults unset",
			content: `[{"name":"cleanup","action":"KustoCleanPermissions",
				"identityFrom":{"resourceGroup":"global","step":"output","name":"identity"}}]`,
			expected: KustoCleanPermissionsStep{StepMeta: meta, IdentityFrom: identity},
		},
		{
			name: "full customization",
			content: `[{"name":"cleanup","action":"KustoCleanPermissions",
				"execute":"{{ .cleanup.execute }}","includeTypes":["User","Group","App"],
				"emailDomain":"example.com","tenantId":"11111111-2222-3333-4444-555555555555",
				"tenantName":"Test Tenant","timeout":"30m",
				"identityFrom":{"resourceGroup":"global","step":"output","name":"identity"}}]`,
			expected: KustoCleanPermissionsStep{
				StepMeta:     meta,
				Execute:      "{{ .cleanup.execute }}",
				IncludeTypes: []string{"User", "Group", "App"},
				EmailDomain:  "example.com",
				TenantID:     "11111111-2222-3333-4444-555555555555",
				TenantName:   "Test Tenant",
				Timeout:      "30m",
				IdentityFrom: identity,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var steps Steps
			if err := json.Unmarshal([]byte(tc.content), &steps); err != nil {
				t.Fatal(err)
			}
			if len(steps) != 1 {
				t.Fatalf("expected one step, got %d", len(steps))
			}
			step, ok := steps[0].(*KustoCleanPermissionsStep)
			if !ok {
				t.Fatalf("expected *KustoCleanPermissionsStep, got %T", steps[0])
			}
			if diff := cmp.Diff(&tc.expected, step); diff != "" {
				t.Errorf("step mismatch (-want +got):\n%s", diff)
			}
			if got, want := step.Description(), "Step cleanup\n  Kind: KustoCleanPermissions\n"; got != want {
				t.Errorf("Description() = %q, want %q", got, want)
			}
			content, err := json.Marshal(steps)
			if err != nil {
				t.Fatal(err)
			}
			var expected, actual interface{}
			if err := json.Unmarshal([]byte(tc.content), &expected); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(content, &actual); err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(expected, actual); diff != "" {
				t.Errorf("round-trip mismatch (-want +got):\n%s", diff)
			}
		})
	}
}
