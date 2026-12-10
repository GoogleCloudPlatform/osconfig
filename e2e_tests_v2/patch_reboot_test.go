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
	"time"

	"github.com/GoogleCloudPlatform/osconfig/e2e_tests_v2/internal/gcp"
	"github.com/GoogleCloudPlatform/osconfig/e2e_tests_v2/internal/testenv"
	"google.golang.org/api/osconfig/v1"
)

const (
	rebootConfigDefault = "DEFAULT"
	rebootConfigNever   = "NEVER"

	bootRecord1Marker     = "OSCONFIG_E2E_BOOT_COUNT_1"
	bootRecord2Marker     = "OSCONFIG_E2E_BOOT_COUNT_2"
	rebootSetupDoneMarker = "OSCONFIG_E2E_REBOOT_SETUP_DONE"

	aptRebootStartupScript = `#!/bin/bash
mkdir -p /var/lib/google
boot_count=0
if [ -f /var/lib/google/osconfig_e2e_boot_count ]; then
  boot_count=$(cat /var/lib/google/osconfig_e2e_boot_count)
fi
boot_count=$((boot_count + 1))
echo "$boot_count" > /var/lib/google/osconfig_e2e_boot_count
echo "OSCONFIG_E2E_BOOT_COUNT_""$boot_count"

if [ -f /var/lib/google/osconfig_e2e_reboot_setup_done ]; then
  rm -f /var/run/reboot-required
  exit 0
fi

which google_osconfig_agent >/dev/null 2>&1 || which google-osconfig-agent >/dev/null 2>&1 || {
  for i in $(seq 1 30); do
    (apt-get update && apt-get install -y google-osconfig-agent) && break
    sleep 5
  done
}
touch /var/run/reboot-required
systemctl daemon-reload
if ! systemctl is-active --quiet google-osconfig-agent; then
  systemctl enable --now google-osconfig-agent || true
fi
touch /var/lib/google/osconfig_e2e_reboot_setup_done
echo "OSCONFIG_E2E_""REBOOT_SETUP_DONE"
`

	elRebootStartupScript = `#!/bin/bash
mkdir -p /var/lib/google
boot_count=0
if [ -f /var/lib/google/osconfig_e2e_boot_count ]; then
  boot_count=$(cat /var/lib/google/osconfig_e2e_boot_count)
fi
boot_count=$((boot_count + 1))
echo "$boot_count" > /var/lib/google/osconfig_e2e_boot_count
echo "OSCONFIG_E2E_BOOT_COUNT_""$boot_count"

if [ -f /var/lib/google/osconfig_e2e_reboot_setup_done ]; then
  exit 0
fi

which google_osconfig_agent >/dev/null 2>&1 || which google-osconfig-agent >/dev/null 2>&1 || {
  sed -i 's/repo_gpgcheck=1/repo_gpgcheck=0/g' /etc/yum.repos.d/google-cloud.repo 2>/dev/null || true
  for i in $(seq 1 30); do
    (dnf install -y --nogpgcheck google-osconfig-agent || yum install -y --nogpgcheck google-osconfig-agent) && break
    sleep 5
  done
}
sleep 2
for i in $(seq 1 30); do
  (dnf reinstall -y --nogpgcheck gnutls || yum reinstall -y --nogpgcheck gnutls) && break
  sleep 5
done
systemctl daemon-reload
if ! systemctl is-active --quiet google-osconfig-agent; then
  systemctl enable --now google-osconfig-agent || true
fi
touch /var/lib/google/osconfig_e2e_reboot_setup_done
echo "OSCONFIG_E2E_""REBOOT_SETUP_DONE"
`

	suseRebootStartupScript = `#!/bin/bash
mkdir -p /var/lib/google
boot_count=0
if [ -f /var/lib/google/osconfig_e2e_boot_count ]; then
  boot_count=$(cat /var/lib/google/osconfig_e2e_boot_count)
fi
boot_count=$((boot_count + 1))
echo "$boot_count" > /var/lib/google/osconfig_e2e_boot_count
echo "OSCONFIG_E2E_BOOT_COUNT_""$boot_count"

if [ -f /var/lib/google/osconfig_e2e_reboot_setup_done ]; then
  exit 0
fi

which google_osconfig_agent >/dev/null 2>&1 || which google-osconfig-agent >/dev/null 2>&1 || {
  for i in $(seq 1 30); do
    (zypper --no-refresh -n -i --no-gpg-checks install google-osconfig-agent || zypper -n -i --no-gpg-checks install google-osconfig-agent) && break
    sleep 5
  done
}
sleep 2
for i in $(seq 1 30); do
  zypper -n --no-gpg-checks in -f dbus-1 && break
  sleep 5
done
systemctl daemon-reload
if ! systemctl is-active --quiet google-osconfig-agent; then
  systemctl enable --now google-osconfig-agent || true
fi
touch /var/lib/google/osconfig_e2e_reboot_setup_done
echo "OSCONFIG_E2E_""REBOOT_SETUP_DONE"
`

	windowsRebootStartupScript = `
New-Item -ItemType Directory -Force -Path 'C:\ProgramData\Google' | Out-Null
$bootFile = 'C:\ProgramData\Google\osconfig_e2e_boot_count'
$bootCount = 0
if (Test-Path $bootFile) {
    $bootCount = [int](Get-Content $bootFile -Raw)
}
$bootCount++
Set-Content -Path $bootFile -Value "$bootCount" -Force
Write-Output ("OSCONFIG_E2E_BOOT_COUNT_" + "$bootCount")

$setupDone = 'C:\ProgramData\Google\osconfig_e2e_reboot_setup_done'
if (Test-Path $setupDone) {
    Remove-Item -Path 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\WindowsUpdate\Auto Update\RebootRequired' -Force -ErrorAction SilentlyContinue
    Remove-ItemProperty -Path 'HKLM:\SYSTEM\CurrentControlSet\Control\Session Manager' -Name 'PendingFileRenameOperations' -Force -ErrorAction SilentlyContinue
    exit 0
}

New-Item -ItemType File -Force -Path 'C:\Windows\Temp\osconfig_reboot_test.tmp' | Out-Null
Set-ItemProperty -Path 'HKLM:\SYSTEM\CurrentControlSet\Control\Session Manager' -Name 'PendingFileRenameOperations' -Type MultiString -Value @("\??\C:\Windows\Temp\osconfig_reboot_test.tmp", "") -Force

$svc = Get-Service google_osconfig_agent -ErrorAction SilentlyContinue
if ($svc -and $svc.Status -ne 'Running') {
    Start-Service google_osconfig_agent -ErrorAction SilentlyContinue
}
Set-Content -Path $setupDone -Value "done" -Force
Write-Output ("OSCONFIG_E2E_" + "REBOOT_SETUP_DONE")
`
)

var (
	aptRebootMetadata = map[string]string{
		gcp.MetadataKeyLinuxStartupScript: aptRebootStartupScript,
	}
	elRebootMetadata = map[string]string{
		gcp.MetadataKeyLinuxStartupScript: elRebootStartupScript,
	}
	suseRebootMetadata = map[string]string{
		gcp.MetadataKeyLinuxStartupScript: suseRebootStartupScript,
	}
	windowsRebootMetadata = map[string]string{
		gcp.MetadataKeyWindowsStartupScript: windowsRebootStartupScript,
	}

	rebootTargets = gcp.TargetsWithFamilyMetadata(gcp.FamilyMetadata{
		DebianBased: aptRebootMetadata,
		RHELBased:   elRebootMetadata,
		SLES:        suseRebootMetadata,
		Windows:     windowsRebootMetadata,
	})
)

func generateRebootPatchJobRequest(desc string, vm *gcp.VM, rebootConfig string, timeout time.Duration) *osconfig.ExecutePatchJobRequest {
	return generateExecutePatchJobRequest(desc, vm, &osconfig.PatchConfig{
		RebootConfig: rebootConfig,
		Apt:          &osconfig.AptSettings{Type: "DIST"},
	}, timeout)
}

func waitForSerialMarker(test *testenv.Test, vm *gcp.VM, marker string) error {
	return gcp.PollUntil(test.Context, test.Suite.Config.PollInterval, fmt.Sprintf("serial output marker %q on %s", marker, vm.Name), func(ctx context.Context) (string, bool, error) {
		serial, err := test.GetSerialOutput(vm)
		if err != nil {
			if gcp.IsTransientComputeError(err) {
				return fmt.Sprintf("transient error reading serial output (%v)", err), false, nil
			}
			return "", false, err
		}
		if !strings.Contains(serial, marker) {
			return fmt.Sprintf("marker %q not yet found in serial output", marker), false, nil
		}
		return fmt.Sprintf("found marker %q", marker), true, nil
	})
}

func verifyVMDidNotReboot(test *testenv.Test, vm *gcp.VM) error {
	serial, err := test.GetSerialOutput(vm)
	if err != nil {
		return fmt.Errorf("failed to read serial output on VM %q: %w", vm.Name, err)
	}
	if boot2Count := strings.Count(serial, bootRecord2Marker); boot2Count > 0 {
		return fmt.Errorf("VM %q rebooted unexpectedly with RebootConfig=NEVER: found second-boot marker %q %d time(s) in serial output", vm.Name, bootRecord2Marker, boot2Count)
	}
	if !strings.Contains(serial, bootRecord1Marker) {
		return fmt.Errorf("VM %q serial output is missing initial-boot marker %q: cannot confirm boot-count startup script ran", vm.Name, bootRecord1Marker)
	}
	return nil
}

func verifyVMRebooted(test *testenv.Test, vm *gcp.VM) error {
	if err := waitForSerialMarker(test, vm, bootRecord2Marker); err != nil {
		return fmt.Errorf("VM %q did not reboot as expected with RebootConfig=DEFAULT (waiting for second-boot marker %q in serial output): %w", vm.Name, bootRecord2Marker, err)
	}
	return nil
}

func verifyPatchJobRequiresReboot(pj *osconfig.PatchJob) error {
	summary := pj.InstanceDetailsSummary
	if summary.SucceededRebootRequiredInstanceCount != 1 || summary.SucceededInstanceCount != 0 {
		return fmt.Errorf("expected patch job summary to report reboot required (SucceededRebootRequiredInstanceCount == 1, SucceededInstanceCount == 0), got summary: %+v", summary)
	}
	return nil
}

func verifyPatchJobDoesNotRequireReboot(pj *osconfig.PatchJob) error {
	summary := pj.InstanceDetailsSummary
	if summary.SucceededInstanceCount != 1 || summary.SucceededRebootRequiredInstanceCount != 0 {
		return fmt.Errorf("expected patch job summary to report no reboot required (SucceededInstanceCount == 1, SucceededRebootRequiredInstanceCount == 0), got summary: %+v", summary)
	}
	return nil
}

// TestOSPatchJobDoesNotReboot verifies that RebootConfig=NEVER prevents rebooting
// even when a reboot is required, reporting SucceededRebootRequiredInstanceCount == 1.
// This migrates "[PatchJob does not reboot]" from e2e_tests/test_suites/patch/patch.go.
func TestOSPatchJobDoesNotReboot(t *testing.T) {
	t.Parallel()

	for _, tc := range rebootTargets {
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

			test.Step("wait for reboot setup", func(ctx context.Context) error {
				return waitForSerialMarker(test, vm, rebootSetupDoneMarker)
			})

			test.Step("wait for OS Config agent ready", func(ctx context.Context) error {
				_, err = test.WaitForInventory(vm)
				return err
			})

			test.Step("execute patch job with RebootConfig NEVER", func(ctx context.Context) error {
				req := generateRebootPatchJobRequest("e2e patch job NEVER reboot test", vm, rebootConfigNever, tc.Timeout)
				job, err = test.ExecutePatchJob(req)
				return err
			})

			test.Step("wait for patch job completion", func(ctx context.Context) error {
				pj, err := test.WaitForPatchJob(job.Name)
				if err != nil {
					return err
				}
				return verifyPatchJobRequiresReboot(pj)
			})

			test.Step("verify VM did not reboot", func(ctx context.Context) error {
				return verifyVMDidNotReboot(test, vm)
			})
		})
	}
}

// TestOSPatchJobTriggersReboot verifies that RebootConfig=DEFAULT triggers a VM reboot
// when a reboot is required, reporting SucceededInstanceCount == 1 and SucceededRebootRequiredInstanceCount == 0.
// This migrates "[PatchJob triggers reboot]" from e2e_tests/test_suites/patch/patch.go.
func TestOSPatchJobTriggersReboot(t *testing.T) {
	t.Parallel()

	for _, tc := range rebootTargets {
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

			test.Step("wait for reboot setup", func(ctx context.Context) error {
				return waitForSerialMarker(test, vm, rebootSetupDoneMarker)
			})

			test.Step("wait for OS Config agent ready", func(ctx context.Context) error {
				_, err = test.WaitForInventory(vm)
				return err
			})

			test.Step("execute patch job with RebootConfig DEFAULT", func(ctx context.Context) error {
				req := generateRebootPatchJobRequest("e2e patch job DEFAULT reboot test", vm, rebootConfigDefault, tc.Timeout)
				job, err = test.ExecutePatchJob(req)
				return err
			})

			test.Step("wait for patch job completion", func(ctx context.Context) error {
				pj, err := test.WaitForPatchJob(job.Name)
				if err != nil {
					return err
				}
				return verifyPatchJobDoesNotRequireReboot(pj)
			})

			test.Step("verify VM rebooted", func(ctx context.Context) error {
				return verifyVMRebooted(test, vm)
			})
		})
	}
}
