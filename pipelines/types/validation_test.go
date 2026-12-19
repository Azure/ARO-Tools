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

package types

import (
	"encoding/json"
	"strings"
	"testing"

	"gotest.tools/v3/assert"

	"sigs.k8s.io/yaml"
)

func TestRGValidate(t *testing.T) {
	testCases := []struct {
		name string
		rg   *ResourceGroup
		err  string
	}{
		{
			name: "missing name",
			rg:   &ResourceGroup{ResourceGroupMeta: &ResourceGroupMeta{}},
			err:  "resource group name is required",
		},
		{
			name: "missing subscription",
			rg:   &ResourceGroup{ResourceGroupMeta: &ResourceGroupMeta{Name: "test"}},
			err:  "subscription is required",
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.rg.Validate()
			assert.Error(t, err, tc.err)
		})
	}

}

func TestPipelineValidate(t *testing.T) {
	testCases := []struct {
		name     string
		pipeline *Pipeline
		err      string
	}{
		{
			name: "missing name",
			pipeline: &Pipeline{
				ResourceGroups: []*ResourceGroup{{ResourceGroupMeta: &ResourceGroupMeta{}}},
			},
			err: "resource group name is required",
		},
		{
			name: "missing subscription",
			pipeline: &Pipeline{
				ResourceGroups: []*ResourceGroup{
					{
						ResourceGroupMeta: &ResourceGroupMeta{Name: "rg"},
					},
				},
			},
			err: "subscription is required",
		},
		{
			name: "missing step dependency",
			pipeline: &Pipeline{
				ResourceGroups: []*ResourceGroup{
					{
						ResourceGroupMeta: &ResourceGroupMeta{
							Name:          "rg1",
							ResourceGroup: "rg1",
							Subscription:  "sub1",
						},
						Steps: []Step{
							&ShellStep{
								StepMeta: StepMeta{
									Name:   "step1",
									Action: "Shell",
								},
								Command: "echo foo",
							},
						},
					},
					{
						ResourceGroupMeta: &ResourceGroupMeta{
							Name:         "rg2",
							Subscription: "sub1",
						},
						Steps: []Step{
							&ShellStep{
								StepMeta: StepMeta{
									Name:      "step2",
									Action:    "Shell",
									DependsOn: []StepDependency{{ResourceGroup: "rg1", Step: "step3"}},
								},
								Command: "echo bar",
							},
						},
					},
				},
			},
			err: "pipeline.resourceGroups[1:rg2].steps[0:step2]: dependency rg1/step3 invalid: resource group rg1 has no step step3",
		},
		{
			name: "duplicate step name",
			pipeline: &Pipeline{
				ResourceGroups: []*ResourceGroup{
					{
						ResourceGroupMeta: &ResourceGroupMeta{
							Name:          "rg1",
							ResourceGroup: "rg1",
							Subscription:  "sub1",
						},
						Steps: []Step{
							&ShellStep{
								StepMeta: StepMeta{
									Name:   "step1",
									Action: "Shell",
								},
								Command: "echo foo",
							},
							&ShellStep{
								StepMeta: StepMeta{
									Name:      "step1",
									Action:    "Shell",
									DependsOn: []StepDependency{{ResourceGroup: "rg1", Step: "step1"}},
								},
								Command: "echo bar",
							},
						},
					},
				},
			},
			err: `pipeline.resourceGroups[0:rg1].steps[1:step1]: step name "step1" duplicated`,
		},
		{
			name: "same step name across groups",
			pipeline: &Pipeline{
				ResourceGroups: []*ResourceGroup{
					{
						ResourceGroupMeta: &ResourceGroupMeta{
							Name:          "rg1",
							ResourceGroup: "rg1",
							Subscription:  "sub1",
						},
						Steps: []Step{
							&ShellStep{
								StepMeta: StepMeta{
									Name:   "step1",
									Action: "Shell",
								},
								Command: "echo foo",
							},
						},
					},
					{
						ResourceGroupMeta: &ResourceGroupMeta{
							Name:         "rg2",
							Subscription: "sub1",
						},
						Steps: []Step{
							&ShellStep{
								StepMeta: StepMeta{
									Name:      "step1",
									Action:    "Shell",
									DependsOn: []StepDependency{{ResourceGroup: "rg1", Step: "step1"}},
								},
								Command: "echo bar",
							},
						},
					},
				},
			},
		},
		{
			name: "valid step dependencies",
			pipeline: &Pipeline{
				ResourceGroups: []*ResourceGroup{
					{
						ResourceGroupMeta: &ResourceGroupMeta{
							Name:          "rg1",
							ResourceGroup: "rg1",
							Subscription:  "sub1",
						},
						Steps: []Step{
							&ShellStep{
								StepMeta: StepMeta{
									Name:   "step1",
									Action: "Shell",
								},
								Command: "echo foo",
							},
						},
					},
					{
						ResourceGroupMeta: &ResourceGroupMeta{
							Name:          "rg2",
							ResourceGroup: "rg2",
							Subscription:  "sub1",
						},
						Steps: []Step{
							&ShellStep{
								StepMeta: StepMeta{
									Name:      "step2",
									Action:    "Shell",
									DependsOn: []StepDependency{{ResourceGroup: "rg1", Step: "step1"}},
								},
								Command: "echo bar",
							},
						},
					},
				},
			},
			err: "",
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.pipeline.Validate()
			if tc.err == "" {
				assert.NilError(t, err)
			} else {
				assert.Error(t, err, tc.err)
			}
		})
	}
}

func TestPipelineValidateEv2StepNameLength(t *testing.T) {
	for _, testCase := range []struct {
		name         string
		regularStep  bool
		serviceGroup string
		expectError  bool
	}{
		{
			name:         "exactly 70 bytes",
			regularStep:  true,
			serviceGroup: "Microsoft.Azure.ARO.HCP." + strings.Repeat("s", 22),
		},
		{
			name:         "regular step over limit",
			regularStep:  true,
			serviceGroup: "Microsoft.Azure.ARO.HCP." + strings.Repeat("s", 23),
			expectError:  true,
		},
		{
			name:         "validation step over limit",
			regularStep:  false,
			serviceGroup: "Microsoft.Azure.ARO.HCP." + strings.Repeat("s", 23),
			expectError:  true,
		},
		{
			name:         "service group without EV2 suffix is not checked",
			regularStep:  true,
			serviceGroup: "Microsoft.Test.Infra",
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			stepMeta := StepMeta{
				Name:   strings.Repeat("t", 34),
				Action: StepActionShell,
			}
			rg := &ResourceGroup{
				ResourceGroupMeta: &ResourceGroupMeta{
					Name:          strings.Repeat("r", 12),
					ResourceGroup: "rg",
					Subscription:  "subscription",
				},
			}
			if testCase.regularStep {
				rg.Steps = Steps{&ShellStep{StepMeta: stepMeta, Command: "echo test"}}
			} else {
				rg.ValidationSteps = ValidationSteps{&ShellValidationStep{
					ShellStep: ShellStep{
						StepMeta: stepMeta,
						Command:  "echo test",
					},
				}}
			}
			pipeline := &Pipeline{
				ServiceGroup:   testCase.serviceGroup,
				ResourceGroups: []*ResourceGroup{rg},
			}

			err := pipeline.Validate()
			if testCase.expectError {
				assert.ErrorContains(t, err, "is 71 UTF-8 bytes; maximum is 70 bytes")
			} else {
				assert.NilError(t, err)
			}
		})
	}
}

func TestGetSchemaForPipeline(t *testing.T) {
	testCases := []struct {
		name              string
		pipeline          map[string]interface{}
		expectedSchemaRef string
		err               string
	}{
		{
			name:              "default schema",
			pipeline:          map[string]interface{}{},
			expectedSchemaRef: defaultSchemaRef,
		},
		{
			name: "explicit schema",
			pipeline: map[string]interface{}{
				"$schema": pipelineSchemaV1Ref,
			},
			expectedSchemaRef: pipelineSchemaV1Ref,
		},
		{
			name: "invalid schema",
			pipeline: map[string]interface{}{
				"$schema": "invalid",
			},
			expectedSchemaRef: "",
			err:               "unsupported schema reference: invalid",
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			schema, ref, err := getSchemaForPipeline(tc.pipeline)
			if tc.err == "" {
				assert.NilError(t, err)
				assert.Assert(t, schema != nil)
				if tc.expectedSchemaRef != "" {
					assert.Equal(t, ref, tc.expectedSchemaRef)
				}
			} else {
				assert.Error(t, err, tc.err)
			}
		})
	}
}

func TestValidatePipelineSchema(t *testing.T) {
	testCases := []struct {
		name              string
		pipeline          map[string]interface{}
		expectedSchemaRef string
		err               string
	}{
		{
			name: "valid shell",
			pipeline: map[string]interface{}{
				"serviceGroup": "test",
				"rolloutName":  "test",
				"resourceGroups": []interface{}{
					map[string]interface{}{
						"name":          "rg",
						"resourceGroup": "rg",
						"subscription":  "sub",
						"steps": []interface{}{
							map[string]interface{}{
								"name":    "step",
								"action":  "Shell",
								"command": "echo hello",
								"shellIdentity": map[string]interface{}{
									"value": "test-msi",
								},
							},
						},
					},
				},
			},
		},
		{
			name: "valid shell timeout",
			pipeline: map[string]interface{}{
				"serviceGroup": "test",
				"rolloutName":  "test",
				"resourceGroups": []interface{}{
					map[string]interface{}{
						"name":          "rg",
						"resourceGroup": "rg",
						"subscription":  "sub",
						"steps": []interface{}{
							map[string]interface{}{
								"name":    "step",
								"action":  "Shell",
								"command": "echo hello",
								"timeout": "75m",
								"shellIdentity": map[string]interface{}{
									"value": "test-msi",
								},
							},
						},
					},
				},
			},
		},
		{
			// identityFrom names the Ev2 managed identity to run as, so it is
			// optional for registrations driven by ambient credentials.
			name: "valid provider feature registration without identityFrom",
			pipeline: map[string]interface{}{
				"serviceGroup": "test",
				"rolloutName":  "test",
				"resourceGroups": []interface{}{
					map[string]interface{}{
						"name":          "rg",
						"resourceGroup": "rg",
						"subscription":  "sub",
						"steps": []interface{}{
							map[string]interface{}{
								"name":              "step",
								"action":            "ProviderFeatureRegistration",
								"providerConfigRef": "some.providers",
							},
						},
					},
				},
			},
		},
		{
			name: "safefly is not authorable",
			pipeline: map[string]interface{}{
				"serviceGroup": "test",
				"rolloutName":  "test",
				"resourceGroups": []interface{}{
					map[string]interface{}{
						"name":          "rg",
						"resourceGroup": "rg",
						"subscription":  "sub",
						"steps": []interface{}{
							map[string]interface{}{
								"name":   "step",
								"action": "SafeFly",
								"shellIdentity": map[string]interface{}{
									"configRef": "safeFlyMsiId",
								},
							},
						},
					},
				},
			},
			err: "pipeline is not compliant with schema pipeline.schema.v1",
		},
		{
			name: "invalid shell timeout",
			pipeline: map[string]interface{}{
				"serviceGroup": "test",
				"rolloutName":  "test",
				"resourceGroups": []interface{}{
					map[string]interface{}{
						"name":          "rg",
						"resourceGroup": "rg",
						"subscription":  "sub",
						"steps": []interface{}{
							map[string]interface{}{
								"name":    "step",
								"action":  "Shell",
								"command": "echo hello",
								"timeout": "tomorrow",
							},
						},
					},
				},
			},
			err: "pipeline is not compliant with schema pipeline.schema.v1",
		},
		{
			name: "valid istio upgrade",
			pipeline: map[string]interface{}{
				"serviceGroup": "test",
				"rolloutName":  "test",
				"resourceGroups": []interface{}{
					map[string]interface{}{
						"name":          "rg",
						"resourceGroup": "rg",
						"subscription":  "sub",
						"aksCluster":    "aks",
						"steps": []interface{}{
							map[string]interface{}{
								"name":   "step",
								"action": "IstioUpgrade",
								"aksCluster": map[string]interface{}{
									"configRef": "svc.aks.name",
								},
							},
						},
					},
				},
			},
		},
		{
			name: "valid istio upgrade with optional fields",
			pipeline: map[string]interface{}{
				"serviceGroup": "test",
				"rolloutName":  "test",
				"resourceGroups": []interface{}{
					map[string]interface{}{
						"name":          "rg",
						"resourceGroup": "rg",
						"subscription":  "sub",
						"aksCluster":    "aks",
						"steps": []interface{}{
							map[string]interface{}{
								"name":   "step",
								"action": "IstioUpgrade",
								"aksCluster": map[string]interface{}{
									"configRef": "svc.aks.name",
								},
								"timeout": "75m",
								"identityFrom": map[string]interface{}{
									"resourceGroup": "rg",
									"step":          "output",
									"name":          "globalMSIId",
								},
							},
						},
					},
				},
			},
		},
		{
			name: "invalid istio upgrade missing aksCluster",
			pipeline: map[string]interface{}{
				"serviceGroup": "test",
				"rolloutName":  "test",
				"resourceGroups": []interface{}{
					map[string]interface{}{
						"name":          "rg",
						"resourceGroup": "rg",
						"subscription":  "sub",
						"aksCluster":    "aks",
						"steps": []interface{}{
							map[string]interface{}{
								"name":   "step",
								"action": "IstioUpgrade",
							},
						},
					},
				},
			},
			err: "pipeline is not compliant with schema pipeline.schema.v1",
		},
		{
			name: "invalid istio upgrade bad timeout",
			pipeline: map[string]interface{}{
				"serviceGroup": "test",
				"rolloutName":  "test",
				"resourceGroups": []interface{}{
					map[string]interface{}{
						"name":          "rg",
						"resourceGroup": "rg",
						"subscription":  "sub",
						"aksCluster":    "aks",
						"steps": []interface{}{
							map[string]interface{}{
								"name":   "step",
								"action": "IstioUpgrade",
								"aksCluster": map[string]interface{}{
									"configRef": "svc.aks.name",
								},
								"timeout": "tomorrow",
							},
						},
					},
				},
			},
			err: "pipeline is not compliant with schema pipeline.schema.v1",
		},
		{
			name: "invalid",
			pipeline: map[string]interface{}{
				"serviceGroup": "test",
				"rolloutName":  "test",
				"resourceGroups": []interface{}{
					map[string]interface{}{
						"name":          "rg",
						"resourceGroup": "rg",
						"subscription":  "sub",
						"aksCluster":    "aks",
						"steps": []interface{}{
							map[string]interface{}{
								"name":   "step",
								"action": "Shell",
							},
						},
					},
				},
			},
			err: "pipeline is not compliant with schema pipeline.schema.v1",
		},
		{
			name: "invalid step name character",
			pipeline: map[string]interface{}{
				"serviceGroup": "Microsoft.Azure.ARO.HCP.Test",
				"rolloutName":  "test",
				"resourceGroups": []interface{}{
					map[string]interface{}{
						"name":          "rg",
						"resourceGroup": "rg",
						"subscription":  "sub",
						"steps": []interface{}{
							map[string]interface{}{
								"name":    "deploy.",
								"action":  "Shell",
								"command": "echo hello",
								"shellIdentity": map[string]interface{}{
									"value": "test-msi",
								},
							},
						},
					},
				},
			},
			err: "pipeline is not compliant with schema pipeline.schema.v1",
		},
		{
			name: "invalid resource group name character",
			pipeline: map[string]interface{}{
				"serviceGroup": "Microsoft.Azure.ARO.HCP.Test",
				"rolloutName":  "test",
				"resourceGroups": []interface{}{
					map[string]interface{}{
						"name":          "resource.",
						"resourceGroup": "rg",
						"subscription":  "sub",
						"steps": []interface{}{
							map[string]interface{}{
								"name":    "deploy",
								"action":  "Shell",
								"command": "echo hello",
								"shellIdentity": map[string]interface{}{
									"value": "test-msi",
								},
							},
						},
					},
				},
			},
			err: "pipeline is not compliant with schema pipeline.schema.v1",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			pipelineBytes, err := yaml.Marshal(tc.pipeline)
			assert.NilError(t, err)
			err = ValidatePipelineSchema(pipelineBytes)
			if tc.err == "" {
				assert.NilError(t, err)
			} else {
				assert.ErrorContains(t, err, tc.err)
			}
		})
	}
}

func TestKustoScriptCleanupSchemaValidation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(map[string]interface{})
	}{
		{name: "valid"},
		{name: "empty scripts", mutate: func(s map[string]interface{}) { s["scripts"] = []string{} }},
		{name: "duplicate scripts", mutate: func(s map[string]interface{}) { s["scripts"] = []string{"legacy-one", "legacy-one"} }},
		{name: "missing cluster", mutate: func(s map[string]interface{}) { delete(s, "clusterName") }},
		{name: "missing enabled", mutate: func(s map[string]interface{}) { delete(s, "enabled") }},
		{name: "missing identity", mutate: func(s map[string]interface{}) { delete(s, "identityFrom") }},
		{name: "unknown field", mutate: func(s map[string]interface{}) { s["deleteAll"] = "true" }},
		{name: "invalid timeout", mutate: func(s map[string]interface{}) { s["timeout"] = "soon" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			step := map[string]interface{}{
				"name":         "cleanup",
				"action":       "KustoScriptCleanup",
				"clusterName":  "test-cluster",
				"databaseName": "test-db",
				"scripts":      []string{"legacy-one", "legacy-two"},
				"enabled":      "true",
				"identityFrom": map[string]interface{}{
					"resourceGroup": "global", "step": "output", "name": "identity",
				},
			}
			if tc.mutate != nil {
				tc.mutate(step)
			}
			content, err := json.Marshal(map[string]interface{}{
				"serviceGroup": "test",
				"rolloutName":  "test",
				"resourceGroups": []interface{}{
					map[string]interface{}{
						"name": "rg", "resourceGroup": "rg", "subscription": "sub",
						"steps": []interface{}{step},
					},
				},
			})
			assert.NilError(t, err)
			err = ValidatePipelineSchema(content)
			if tc.mutate != nil {
				assert.ErrorContains(t, err, "pipeline is not compliant with schema")
				return
			}
			assert.NilError(t, err)
			rawSteps, err := json.Marshal([]interface{}{step})
			assert.NilError(t, err)
			var steps Steps
			assert.NilError(t, json.Unmarshal(rawSteps, &steps))
			_, ok := steps[0].(*KustoScriptCleanupStep)
			assert.Assert(t, ok, "cleanup action must decode to its native step type")
		})
	}
}

func TestKustoCleanPermissionsSchemaValidation(t *testing.T) {
	const schemaErr = "pipeline is not compliant with schema pipeline.schema.v1"
	for _, tc := range []struct {
		name   string
		mutate func(map[string]interface{})
		err    string
	}{
		{name: "valid minimal"},
		{name: "valid tenant selector only", mutate: func(s map[string]interface{}) { s["tenantId"] = "11111111-2222-3333-4444-555555555555" }},
		{name: "valid email selector only", mutate: func(s map[string]interface{}) { s["emailDomain"] = "example.com" }},
		{name: "valid display name selector only", mutate: func(s map[string]interface{}) { s["tenantName"] = "Other Tenant" }},
		{name: "valid full customization", mutate: func(s map[string]interface{}) {
			s["execute"] = "true"
			s["includeTypes"] = []string{"User", "Group", "App"}
			s["emailDomain"] = "example.com"
			s["tenantId"] = "11111111-2222-3333-4444-555555555555"
			s["tenantName"] = "Test Tenant"
			s["timeout"] = "30m"
		}},
		{name: "valid templated execute", mutate: func(s map[string]interface{}) { s["execute"] = "{{ .cleanup.execute }}" }},
		{name: "valid explicit dry-run", mutate: func(s map[string]interface{}) { s["execute"] = "false" }},
		{name: "missing action", mutate: func(s map[string]interface{}) { delete(s, "action") }, err: schemaErr},
		{name: "missing name", mutate: func(s map[string]interface{}) { delete(s, "name") }, err: schemaErr},
		{name: "missing identity", mutate: func(s map[string]interface{}) { delete(s, "identityFrom") }, err: schemaErr},
		{name: "empty include types", mutate: func(s map[string]interface{}) { s["includeTypes"] = []string{} }, err: schemaErr},
		{name: "duplicate include types", mutate: func(s map[string]interface{}) { s["includeTypes"] = []string{"User", "User"} }, err: schemaErr},
		{name: "invalid include type", mutate: func(s map[string]interface{}) { s["includeTypes"] = []string{"ServicePrincipal"} }, err: schemaErr},
		{name: "non-array include types", mutate: func(s map[string]interface{}) { s["includeTypes"] = "User" }, err: schemaErr},
		{name: "non-string include type", mutate: func(s map[string]interface{}) { s["includeTypes"] = []interface{}{true} }, err: schemaErr},
		{name: "empty email domain", mutate: func(s map[string]interface{}) { s["emailDomain"] = "" }, err: schemaErr},
		{name: "empty tenant ID", mutate: func(s map[string]interface{}) { s["tenantId"] = "" }, err: schemaErr},
		{name: "empty tenant name", mutate: func(s map[string]interface{}) { s["tenantName"] = "" }, err: schemaErr},
		{name: "non-string email domain", mutate: func(s map[string]interface{}) { s["emailDomain"] = true }, err: schemaErr},
		{name: "non-string tenant ID", mutate: func(s map[string]interface{}) { s["tenantId"] = 42 }, err: schemaErr},
		{name: "non-string tenant name", mutate: func(s map[string]interface{}) { s["tenantName"] = []string{"Test Tenant"} }, err: schemaErr},
		{name: "empty execute", mutate: func(s map[string]interface{}) { s["execute"] = "" }, err: schemaErr},
		{name: "boolean execute", mutate: func(s map[string]interface{}) { s["execute"] = true }, err: schemaErr},
		{name: "invalid timeout", mutate: func(s map[string]interface{}) { s["timeout"] = "soon" }, err: schemaErr},
		{name: "unknown field", mutate: func(s map[string]interface{}) { s["deleteAll"] = "true" }, err: schemaErr},
		{name: "reject resource group scope", mutate: func(s map[string]interface{}) { s["resourceGroup"] = "rg" }, err: schemaErr},
		{name: "reject subscription override", mutate: func(s map[string]interface{}) { s["subscription"] = "other" }, err: schemaErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			step := map[string]interface{}{
				"name":   "cleanup",
				"action": "KustoCleanPermissions",
				"identityFrom": map[string]interface{}{
					"resourceGroup": "global", "step": "output", "name": "identity",
				},
			}
			if tc.mutate != nil {
				tc.mutate(step)
			}
			content, err := json.Marshal(map[string]interface{}{
				"serviceGroup": "test",
				"rolloutName":  "test",
				"resourceGroups": []interface{}{
					map[string]interface{}{
						"name": "rg", "resourceGroup": "rg", "subscription": "sub",
						"steps": []interface{}{step},
					},
				},
			})
			assert.NilError(t, err)
			err = ValidatePipelineSchema(content)
			if tc.err == "" {
				assert.NilError(t, err)
			} else {
				assert.ErrorContains(t, err, tc.err)
			}
		})
	}
}

func TestARMStackSchemaValidation(t *testing.T) {
	const schemaErr = "pipeline is not compliant with schema pipeline.schema.v1"
	createStep := func() map[string]interface{} {
		return map[string]interface{}{
			"name":             "deploy",
			"action":           "ARMStack",
			"template":         "templates/main.bicep",
			"parameters":       "configurations/main.tmpl.bicepparam",
			"deploymentLevel":  "ResourceGroup",
			"actionOnUnmanage": "delete",
		}
	}
	deleteStep := func() map[string]interface{} {
		return map[string]interface{}{
			"name":                         "remove-acrs-stack",
			"action":                       "ARMStack",
			"operation":                    "delete",
			"deploymentLevel":              "ResourceGroup",
			"deploymentStackNameForDelete": map[string]interface{}{"value": "Global.singleton.acrs"},
			"actionOnUnmanage":             "detach",
			"identityFrom": map[string]interface{}{
				"resourceGroup": "global",
				"step":          "output",
				"name":          "globalMSIId",
			},
		}
	}

	for _, tc := range []struct {
		name   string
		step   func() map[string]interface{}
		mutate func(step map[string]interface{})
		err    string
	}{
		{name: "create without operation", step: createStep},
		{name: "create with explicit operation", step: createStep, mutate: func(s map[string]interface{}) { s["operation"] = "createOrUpdate" }},
		{name: "create missing template", step: createStep, mutate: func(s map[string]interface{}) { delete(s, "template") }, err: schemaErr},
		{name: "create missing parameters", step: createStep, mutate: func(s map[string]interface{}) { delete(s, "parameters") }, err: schemaErr},
		{name: "create missing actionOnUnmanage", step: createStep, mutate: func(s map[string]interface{}) { delete(s, "actionOnUnmanage") }, err: schemaErr},
		{name: "create rejects deploymentStackNameForDelete", step: createStep, mutate: func(s map[string]interface{}) {
			s["deploymentStackNameForDelete"] = map[string]interface{}{"value": "Global.singleton.acrs"}
		}, err: schemaErr},
		{name: "create rejects identityFrom", step: createStep, mutate: func(s map[string]interface{}) {
			s["identityFrom"] = map[string]interface{}{"resourceGroup": "global", "step": "output", "name": "globalMSIId"}
		}, err: schemaErr},
		{name: "create rejects timeout", step: createStep, mutate: func(s map[string]interface{}) { s["timeout"] = "30m" }, err: schemaErr},
		{name: "unknown operation", step: createStep, mutate: func(s map[string]interface{}) { s["operation"] = "destroy" }, err: schemaErr},

		{name: "delete with detach", step: deleteStep},
		{name: "delete with delete", step: deleteStep, mutate: func(s map[string]interface{}) { s["actionOnUnmanage"] = "delete" }},
		{name: "delete with timeout", step: deleteStep, mutate: func(s map[string]interface{}) { s["timeout"] = "30m" }},
		{name: "delete with name from config", step: deleteStep, mutate: func(s map[string]interface{}) {
			s["deploymentStackNameForDelete"] = map[string]interface{}{"configRef": "global.acrStackName"}
		}},
		{name: "delete with name from input", step: deleteStep, mutate: func(s map[string]interface{}) {
			s["deploymentStackNameForDelete"] = map[string]interface{}{"input": map[string]interface{}{"resourceGroup": "global", "step": "output", "name": "stackName"}}
		}},
		{name: "delete missing deploymentStackNameForDelete", step: deleteStep, mutate: func(s map[string]interface{}) { delete(s, "deploymentStackNameForDelete") }, err: schemaErr},
		{name: "delete with bare string deploymentStackNameForDelete", step: deleteStep, mutate: func(s map[string]interface{}) { s["deploymentStackNameForDelete"] = "Global.singleton.acrs" }, err: schemaErr},
		{name: "delete missing actionOnUnmanage", step: deleteStep, mutate: func(s map[string]interface{}) { delete(s, "actionOnUnmanage") }, err: schemaErr},
		{name: "delete missing identityFrom", step: deleteStep, mutate: func(s map[string]interface{}) { delete(s, "identityFrom") }, err: schemaErr},
		{name: "delete invalid timeout", step: deleteStep, mutate: func(s map[string]interface{}) { s["timeout"] = "soon" }, err: schemaErr},
		{name: "delete at subscription level", step: deleteStep, mutate: func(s map[string]interface{}) { s["deploymentLevel"] = "Subscription" }, err: schemaErr},
		{name: "delete rejects template", step: deleteStep, mutate: func(s map[string]interface{}) { s["template"] = "templates/main.bicep" }, err: schemaErr},
		{name: "delete rejects parameters", step: deleteStep, mutate: func(s map[string]interface{}) { s["parameters"] = "main.bicepparam" }, err: schemaErr},
		{name: "delete rejects variables", step: deleteStep, mutate: func(s map[string]interface{}) {
			s["variables"] = []interface{}{map[string]interface{}{"name": "x", "value": "y"}}
		}, err: schemaErr},
		{name: "delete rejects bypassStackOutOfSyncError", step: deleteStep, mutate: func(s map[string]interface{}) { s["bypassStackOutOfSyncError"] = true }, err: schemaErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			step := tc.step()
			if tc.mutate != nil {
				tc.mutate(step)
			}
			pipeline := map[string]interface{}{
				"serviceGroup": "test",
				"rolloutName":  "test",
				"resourceGroups": []interface{}{
					map[string]interface{}{
						"name":          "rg",
						"resourceGroup": "rg",
						"subscription":  "sub",
						"steps":         []interface{}{step},
					},
				},
			}
			pipelineBytes, err := yaml.Marshal(pipeline)
			assert.NilError(t, err)
			err = ValidatePipelineSchema(pipelineBytes)
			if tc.err == "" {
				assert.NilError(t, err)
			} else {
				assert.ErrorContains(t, err, tc.err)
			}
		})
	}
}

func TestGrafanaADXIntegrationsSchemaValidation(t *testing.T) {
	newPipeline := func(adx map[string]interface{}) map[string]interface{} {
		return map[string]interface{}{
			"serviceGroup": "test",
			"rolloutName":  "test",
			"resourceGroups": []interface{}{
				map[string]interface{}{
					"name":          "rg",
					"resourceGroup": "rg",
					"subscription":  "sub",
					"steps": []interface{}{
						map[string]interface{}{
							"name":        "grafana",
							"action":      "GrafanaManage",
							"grafanaName": map[string]interface{}{"value": "grafana"},
							"location":    map[string]interface{}{"value": "eastus"},
							"adx":         adx,
							"identityFrom": map[string]interface{}{
								"resourceGroup": "rg",
								"step":          "identity",
								"name":          "resourceId",
							},
						},
					},
				},
			},
		}
	}
	validate := func(t *testing.T, pipeline map[string]interface{}) error {
		t.Helper()
		content, err := json.Marshal(pipeline)
		assert.NilError(t, err)
		return ValidatePipelineSchema(content)
	}

	t.Run("valid", func(t *testing.T) {
		err := validate(t, newPipeline(map[string]interface{}{
			"enabled":          map[string]interface{}{"value": "true"},
			"environment":      map[string]interface{}{"value": "int"},
			"geographies":      map[string]interface{}{"value": "eus,wus"},
			"scenario":         map[string]interface{}{"configRef": "grafana.adx.scenario"},
			"targetResourceId": map[string]interface{}{"configRef": "grafana.adx.targetResourceId"},
		}))
		assert.NilError(t, err)
	})

	t.Run("enabled required", func(t *testing.T) {
		err := validate(t, newPipeline(map[string]interface{}{
			"geographies": map[string]interface{}{"value": "eus"},
		}))
		assert.ErrorContains(t, err, "pipeline is not compliant with schema")
	})

	t.Run("unknown field rejected", func(t *testing.T) {
		err := validate(t, newPipeline(map[string]interface{}{
			"enabled": map[string]interface{}{"value": "true"},
			"unknown": map[string]interface{}{"value": "value"},
		}))
		assert.ErrorContains(t, err, "pipeline is not compliant with schema")
	})
}
