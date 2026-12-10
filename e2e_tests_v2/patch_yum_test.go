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

func generateYumPatchJobRequest(desc string, vm *gcp.VM, yum *osconfig.YumSettings, timeout time.Duration) *osconfig.ExecutePatchJobRequest {
	return generateExecutePatchJobRequest(desc, vm, &osconfig.PatchConfig{
		RebootConfig: "DEFAULT",
		Yum:          yum,
	}, timeout)
}

// TestOSPatchYum verifies that YUM patching succeeds with various settings such as
// security, minimal, package excludes, and exclusive packages.
// This migrates "[YUM security, minimal and excludes]" and "[YUM exclusive patches]"
// from e2e_tests/test_suites/patch/patch.go.
func TestOSPatchYum(t *testing.T) {
	t.Parallel()

	yumSettingsCases := []struct {
		name     string
		settings *osconfig.YumSettings
	}{
		{
			name: "excludes",
			settings: &osconfig.YumSettings{
				Security: true,
				Minimal:  true,
				Excludes: []string{"pkg1", "pkg2", "/pkg3/"},
			},
		},
		{
			name: "exclusive_packages",
			settings: &osconfig.YumSettings{
				ExclusivePackages: []string{"pkg1", "pk3"},
			},
		},
	}

	for _, sc := range yumSettingsCases {
		for _, tc := range gcp.RHELBasedTargets {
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

				test.Step("execute patch job with YUM settings", func(ctx context.Context) error {
					req := generateYumPatchJobRequest(fmt.Sprintf("e2e yum %s patch job test", sc.name), vm, sc.settings, tc.Timeout)
					job, err = test.ExecutePatchJob(req)
					return err
				})

				test.Step("wait for patch job completion", func(ctx context.Context) error {
					pj, err := test.WaitForPatchJob(job.Name)
					if err != nil {
						return err
					}
					if pj.InstanceDetailsSummary.SucceededInstanceCount != 1 {
						return fmt.Errorf("expected 1 succeeded instance after YUM patch job, got summary: %+v", pj.InstanceDetailsSummary)
					}
					return nil
				})
			})
		}
	}
}
