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

func generateAptPatchJobRequest(desc string, vm *gcp.VM, apt *osconfig.AptSettings, timeout time.Duration) *osconfig.ExecutePatchJobRequest {
	return generateExecutePatchJobRequest(desc, vm, &osconfig.PatchConfig{
		RebootConfig: "DEFAULT",
		Apt:          apt,
	}, timeout)
}

// TestOSPatchApt verifies that APT patching with dist-upgrade succeeds with various settings
// such as package excludes and exclusive packages.
// This migrates "[APT dist-upgrade, excludes]" and "[APT dist-upgrade, exclusive packages]"
// from e2e_tests/test_suites/patch/patch.go.
func TestOSPatchApt(t *testing.T) {
	t.Parallel()

	aptSettingsCases := []struct {
		name     string
		settings *osconfig.AptSettings
	}{
		{
			name: "excludes",
			settings: &osconfig.AptSettings{
				Type:     "DIST",
				Excludes: []string{"pkg1", "/pkg2/"},
			},
		},
		{
			name: "exclusive_packages",
			settings: &osconfig.AptSettings{
				Type:              "DIST",
				ExclusivePackages: []string{"pkg1"},
			},
		},
	}

	for _, sc := range aptSettingsCases {
		for _, tc := range gcp.DebianBasedTargets {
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

				test.Step("execute patch job with APT settings", func(ctx context.Context) error {
					req := generateAptPatchJobRequest(fmt.Sprintf("e2e apt %s patch job test", sc.name), vm, sc.settings, tc.Timeout)
					job, err = test.ExecutePatchJob(req)
					return err
				})

				test.Step("wait for patch job completion", func(ctx context.Context) error {
					pj, err := test.WaitForPatchJob(job.Name)
					if err != nil {
						return err
					}
					if pj.InstanceDetailsSummary.SucceededInstanceCount != 1 {
						return fmt.Errorf("expected 1 succeeded instance after APT patch job, got summary: %+v", pj.InstanceDetailsSummary)
					}
					return nil
				})
			})
		}
	}
}

func aptDowngradeStartupScript() string {
	return `#!/bin/bash
mkdir -p /tmp/pkg/DEBIAN
cat <<'EOF' > /tmp/pkg/DEBIAN/control
Package: osconfig-test-downgrade
Version: 2.0
Architecture: all
Maintainer: test
Description: test
EOF
chmod 0755 /tmp/pkg/DEBIAN
dpkg-deb --root-owner-group -b /tmp/pkg /tmp/pkg_2.0.deb && dpkg -i /tmp/pkg_2.0.deb
sed -i 's/2.0/1.0/' /tmp/pkg/DEBIAN/control
mkdir -p /var/local/apt-repo
dpkg-deb --root-owner-group -b /tmp/pkg /var/local/apt-repo/pkg_1.0.deb
size=$(stat -c%s /var/local/apt-repo/pkg_1.0.deb)
md5=$(md5sum /var/local/apt-repo/pkg_1.0.deb | cut -d' ' -f1)
sha256=$(sha256sum /var/local/apt-repo/pkg_1.0.deb | cut -d' ' -f1)
dpkg-deb -I /var/local/apt-repo/pkg_1.0.deb control > /var/local/apt-repo/Packages
cat <<EOF >> /var/local/apt-repo/Packages
Filename: ./pkg_1.0.deb
Size: $size
MD5sum: $md5
SHA256: $sha256

EOF
echo "deb [trusted=yes] file:/var/local/apt-repo ./" > /etc/apt/sources.list.d/local.list
cat <<'EOF' > /etc/apt/preferences.d/downgrade
Package: osconfig-test-downgrade
Pin: version 1.0
Pin-priority: 9999
EOF
apt-get update || true
`
}

// TestOSPatchAptDowngrade verifies that APT dist-upgrade patching succeeds even when a package needs to be downgraded.
// It sets up a local repository with a pinned older package version to trigger the APT downgrade condition
// ("E: Packages were downgraded and -y was used without --allow-downgrades.") and verifies that the agent
// automatically retries with --allow-downgrades.
func TestOSPatchAptDowngrade(t *testing.T) {
	t.Parallel()

	targets := gcp.WithTargetsMetadata(gcp.DebianTargets, map[string]string{
		gcp.MetadataKeyLinuxStartupScript: aptDowngradeStartupScript(),
	})

	for _, tc := range targets {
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

			test.Step("execute patch job with APT downgrade", func(ctx context.Context) error {
				req := generateAptPatchJobRequest("e2e apt downgrade patch job test", vm, &osconfig.AptSettings{
					Type: "DIST",
				}, tc.Timeout)
				job, err = test.ExecutePatchJob(req)
				return err
			})

			test.Step("wait for patch job completion", func(ctx context.Context) error {
				pj, err := test.WaitForPatchJob(job.Name)
				if err != nil {
					return err
				}
				if pj.InstanceDetailsSummary.SucceededInstanceCount != 1 {
					return fmt.Errorf("expected 1 succeeded instance after APT downgrade patch job, got summary: %+v", pj.InstanceDetailsSummary)
				}
				return nil
			})
		})
	}
}
