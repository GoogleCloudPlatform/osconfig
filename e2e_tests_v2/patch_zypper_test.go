//go:build e2e

//  Copyright 2026 Google LLC
//
//  Licensed under the Apache License, Version 2.0 (the "License");
//  you may not use this file except in compliance with the License.
//  You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
//  Unless required by applicable law or agreed to in writing, software
//  distributed under the License is distributed on an "AS IS" BASIS,
//  WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
//  See the License for the specific language governing permissions and
//  limitations under the License.

package e2etests_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/GoogleCloudPlatform/osconfig/e2e_tests_v2/internal/gcp"
	"github.com/GoogleCloudPlatform/osconfig/e2e_tests_v2/internal/testenv"
	"google.golang.org/api/osconfig/v1"
)

func generateZypperPatchJobRequest(desc string, vm *gcp.VM, zypper *osconfig.ZypperSettings, timeout time.Duration) *osconfig.ExecutePatchJobRequest {
	return generateExecutePatchJobRequest(desc, vm, &osconfig.PatchConfig{
		RebootConfig: "DEFAULT",
		Zypper:       zypper,
	}, timeout)
}

// TestOSPatchZypper verifies that Zypper patching succeeds with various settings such as
// excludes, WithOptional, WithUpdate, categories, severities, and exclusive patches.
// This migrates "[Zypper excludes, WithOptional, WithUpdate, Categories and Severities]"
// and "[Zypper exclusivePatches]" from e2e_tests/test_suites/patch/patch.go.
func TestOSPatchZypper(t *testing.T) {
	t.Parallel()

	zypperSettingsCases := []struct {
		name     string
		settings *osconfig.ZypperSettings
	}{
		{
			name: "excludes",
			settings: &osconfig.ZypperSettings{
				Excludes:     []string{"patch-1", "/patch-2/"},
				WithOptional: true,
				WithUpdate:   true,
				Categories:   []string{"security", "recommended", "feature"},
				Severities:   []string{"critical", "important", "moderate", "low"},
			},
		},
		{
			name: "exclusive_patches",
			settings: &osconfig.ZypperSettings{
				ExclusivePatches: []string{"patch-1"},
			},
		},
	}

	for _, sc := range zypperSettingsCases {
		for _, tc := range gcp.SLESTargets {
			t.Run(fmt.Sprintf("%s/%s", sc.name, tc.Name), func(t *testing.T) {
				t.Parallel()

				test := testenv.New(t, tc.Timeout)

				var (
					vm  *gcp.VM
					job *osconfig.PatchJob
					err error
				)

				test.Step("create VM", func(ctx context.Context) error {
					vm, err = test.CreateVM(tc.Image, tc.MachineType, generateVmMetadata(tc.ExtraMetadata))
					return err
				})

				test.Step("wait for OS Config agent ready", func(ctx context.Context) error {
					_, err = test.WaitForInventory(vm)
					return err
				})

				test.Step("execute patch job with Zypper settings", func(ctx context.Context) error {
					req := generateZypperPatchJobRequest(fmt.Sprintf("e2e zypper %s patch job test", sc.name), vm, sc.settings, tc.Timeout)
					job, err = test.ExecutePatchJob(req)
					return err
				})

				test.Step("wait for patch job completion", func(ctx context.Context) error {
					_, err = test.WaitForPatchJob(job.Name)
					return err
				})
			})
		}
	}
}
