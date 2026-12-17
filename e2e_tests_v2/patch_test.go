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

func generateVmMetadata(extraMeta map[string]string) map[string]string {
	meta := map[string]string{
		"osconfig-disabled-features": "guestpolicies",
	}
	for k, v := range extraMeta {
		meta[k] = v
	}
	return meta
}

func generateExecutePatchJobRequest(desc string, vm *gcp.VM, patchConfig *osconfig.PatchConfig, timeout time.Duration) *osconfig.ExecutePatchJobRequest {
	return &osconfig.ExecutePatchJobRequest{
		Description: fmt.Sprintf("%s for %s", desc, vm.Name),
		InstanceFilter: &osconfig.PatchInstanceFilter{
			Instances: []string{fmt.Sprintf("zones/%s/instances/%s", vm.Zone, vm.Name)},
		},
		PatchConfig: patchConfig,
		Duration:    fmt.Sprintf("%ds", int(timeout.Seconds())),
	}
}

// TestOSPatchJobExecution verifies basic OS Patch Job execution across supported
// OS images using the default PatchConfig.
// This migrates the "[Execute PatchJob]" tests from e2e_tests/test_suites/patch/patch.go.
func TestOSPatchJobExecution(t *testing.T) {
	t.Parallel()

	for _, tc := range gcp.AllTargets {
		t.Run(tc.Name, func(t *testing.T) {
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

			test.Step("execute patch job", func(ctx context.Context) error {
				req := generateExecutePatchJobRequest("e2e patch job test", vm, &osconfig.PatchConfig{RebootConfig: "DEFAULT"}, tc.Timeout)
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
