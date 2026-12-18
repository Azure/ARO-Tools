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
	"fmt"
	"reflect"
	"testing"

	"github.com/go-logr/logr/testr"
	"github.com/spf13/cobra"
)

func TestSelectorPreset(t *testing.T) {
	for mask := 0; mask < 8; mask++ {
		t.Run(fmt.Sprint(mask), func(t *testing.T) {
			raw := testOptions()
			cmd := &cobra.Command{}
			if err := BindOptions(raw, cmd); err != nil {
				t.Fatal(err)
			}
			var flags []string
			if mask&1 != 0 {
				flags = append(flags, "--email-domain=example.com")
			}
			if mask&2 != 0 {
				flags = append(flags, "--tenant-id=11111111-2222-3333-4444-555555555555")
			}
			if mask&4 != 0 {
				flags = append(flags, "--tenant-name=Other Tenant")
			}
			if err := cmd.ParseFlags(flags); err != nil {
				t.Fatal(err)
			}
			before := *raw
			opts := completedTestOptions(t, raw, testr.New(t), nil)
			if !reflect.DeepEqual(*raw, before) {
				t.Fatal("validation mutated raw options")
			}
			for _, tc := range []struct {
				email, tenantID, tenantName, fqn string
				want                             bool
			}{
				{email: "user@ame.gbl", want: mask == 0},
				{tenantID: "33e01921-4d64-4f8c-a055-5bdaffd5e33d", want: mask == 0},
				{tenantName: "MS Azure Cloud", want: mask == 0},
				{email: "user@example.com", want: mask&1 != 0},
				{tenantID: "11111111-2222-3333-4444-555555555555", want: mask&2 != 0},
				{fqn: "aaduser=user;11111111-2222-3333-4444-555555555555", want: mask&2 != 0},
				{tenantName: "Other Tenant", want: mask&4 != 0},
				{},
			} {
				if got := opts.matches("User", tc.email, tc.tenantID, tc.tenantName, tc.fqn); got != tc.want {
					t.Fatalf("matches(%+v) = %v, want %v", tc, got, tc.want)
				}
			}
		})
	}
}

func TestExplicitAMESelectorDoesNotEnableOtherSelectors(t *testing.T) {
	raw := testOptions()
	raw.EmailDomain = "ame.gbl"
	opts := completedTestOptions(t, raw, testr.New(t), nil)
	if !opts.matches("User", "user@ame.gbl", "", "", "") ||
		opts.matches("User", "", "33e01921-4d64-4f8c-a055-5bdaffd5e33d", "MS Azure Cloud", "") {
		t.Fatal("an explicit AME email selector must not enable tenant selectors")
	}
}
