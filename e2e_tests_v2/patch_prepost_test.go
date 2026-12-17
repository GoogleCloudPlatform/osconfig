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
	"strings"
	"testing"

	"github.com/GoogleCloudPlatform/osconfig/e2e_tests_v2/internal/gcp"
	"github.com/GoogleCloudPlatform/osconfig/e2e_tests_v2/internal/testenv"
	"google.golang.org/api/osconfig/v1"
)

const (
	linuxLocalPrePatchScript = `
cat << 'EOF' | tee /linux_local_pre_patch_script.sh ./linux_local_pre_patch_script.sh
#!/bin/sh
echo "pre-step ran"
exit 0
EOF
chmod +x /linux_local_pre_patch_script.sh ./linux_local_pre_patch_script.sh
`

	windowsLocalPostPatchScript = `
New-Item -Path 'C:\Windows\System32' -Name "windows_local_post_patch_script.ps1" -ItemType "file" -Value 'Write-Output "post-step ran"' -Force
`
)

func patchConfigWithPrePostSteps() *osconfig.PatchConfig {
	return &osconfig.PatchConfig{
		RebootConfig: "DEFAULT",
		PreStep: &osconfig.ExecStep{
			LinuxExecStepConfig: &osconfig.ExecStepConfig{
				LocalPath:   "./linux_local_pre_patch_script.sh",
				Interpreter: "SHELL",
			},
			WindowsExecStepConfig: &osconfig.ExecStepConfig{
				GcsObject: &osconfig.GcsObject{
					Bucket:           "osconfig-agent-end2end-test-resources",
					Object:           "OSPatch/windows_gcs_pre_patch_script.ps1",
					GenerationNumber: 1571249543230832,
				},
				Interpreter: "POWERSHELL",
			},
		},
		PostStep: &osconfig.ExecStep{
			LinuxExecStepConfig: &osconfig.ExecStepConfig{
				GcsObject: &osconfig.GcsObject{
					Bucket:           "osconfig-agent-end2end-test-resources",
					Object:           "OSPatch/linux_gcs_post_patch_script",
					GenerationNumber: 1570567792146617,
				},
			},
			WindowsExecStepConfig: &osconfig.ExecStepConfig{
				LocalPath:   `C:\Windows\System32\windows_local_post_patch_script.ps1`,
				Interpreter: "POWERSHELL",
			},
		},
	}
}

func prePostMetadata(tc gcp.OSTarget) map[string]string {
	meta := generateVmMetadata(tc.ExtraMetadata)

	scriptKey, defaultScript := gcp.DefaultStartupScript(tc.Image)
	if strings.Contains(strings.ToLower(tc.Image), "windows") {
		meta[scriptKey] = defaultScript + "\n" + windowsLocalPostPatchScript
	} else {
		meta[scriptKey] = defaultScript + "\n" + linuxLocalPrePatchScript
	}
	return meta
}

// TestOSPatchPrePostSteps verifies that pre-step and post-step execution succeeds
// for both Linux and Windows instances using local and GCS-hosted scripts.
// This migrates "[PatchJob runs pre-step and post-step]" from e2e_tests/test_suites/patch/patch.go.
func TestOSPatchPrePostSteps(t *testing.T) {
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
				vm, err = test.CreateVM(tc.Image, tc.MachineType, prePostMetadata(tc))
				return err
			})

			test.Step("wait for OS Config agent ready", func(ctx context.Context) error {
				_, err = test.WaitForInventory(vm)
				return err
			})

			test.Step("execute patch job with pre and post steps", func(ctx context.Context) error {
				req := generateExecutePatchJobRequest("e2e pre/post steps patch job test", vm, patchConfigWithPrePostSteps(), tc.Timeout)
				job, err = test.ExecutePatchJob(req)
				return err
			})

			test.Step("wait for patch job completion", func(ctx context.Context) error {
				pj, err := test.WaitForPatchJob(job.Name)
				if err != nil {
					return err
				}
				if pj.InstanceDetailsSummary.SucceededInstanceCount != 1 {
					return fmt.Errorf("expected 1 succeeded instance after pre/post steps patch job, got summary: %+v", pj.InstanceDetailsSummary)
				}
				return nil
			})
		})
	}
}
