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

package gcp

import "time"

const (
	// DefaultLinuxTimeout is the default test execution timeout for Linux instances.
	DefaultLinuxTimeout = 45 * time.Minute
	// DefaultWindowsTimeout is the default test execution timeout for Windows instances.
	DefaultWindowsTimeout = 70 * time.Minute

	// Canonical Google Cloud Compute Engine image family paths for OS Config E2E tests.

	// Debian
	imageDebian12 = "projects/debian-cloud/global/images/family/debian-12"
	imageDebian13 = "projects/debian-cloud/global/images/family/debian-13"

	// Ubuntu
	imageUbuntu2204 = "projects/ubuntu-os-cloud/global/images/family/ubuntu-2204-lts"
	imageUbuntu2404 = "projects/ubuntu-os-cloud/global/images/family/ubuntu-2404-lts-amd64"

	// Enterprise Linux (RHEL, CentOS Stream, Rocky Linux)
	imageRHEL8         = "projects/rhel-cloud/global/images/family/rhel-8"
	imageRHEL9         = "projects/rhel-cloud/global/images/family/rhel-9"
	imageCentOSStream9 = "projects/centos-cloud/global/images/family/centos-stream-9"
	imageRockyLinux8   = "projects/rocky-linux-cloud/global/images/family/rocky-linux-8-optimized-gcp"
	imageRockyLinux9   = "projects/rocky-linux-cloud/global/images/family/rocky-linux-9-optimized-gcp"

	// SUSE / openSUSE
	imageSLES12       = "projects/suse-cloud/global/images/family/sles-12"
	imageSLES15       = "projects/suse-cloud/global/images/family/sles-15"
	imageOpenSUSELeap = "projects/opensuse-cloud/global/images/family/opensuse-leap"

	// Windows Server
	imageWindows2016     = "projects/windows-cloud/global/images/family/windows-2016"
	imageWindows2019     = "projects/windows-cloud/global/images/family/windows-2019"
	imageWindows2022     = "projects/windows-cloud/global/images/family/windows-2022"
	imageWindows2025     = "projects/windows-cloud/global/images/family/windows-2025"
	imageWindows2025Core = "projects/windows-cloud/global/images/family/windows-2025-core"

	// Container-Optimized OS (COS)
	imageCOSStable = "projects/cos-cloud/global/images/family/cos-stable"
	imageCOSBeta   = "projects/cos-cloud/global/images/family/cos-beta"
	imageCOSDev    = "projects/cos-cloud/global/images/family/cos-dev"

	// WindowsWSUSSetupScript configures local WSUS settings for Windows test VMs.
	WindowsWSUSSetupScript = `
$wsusServer = '192.168.0.2'
$testConnection = Test-NetConnection -ComputerName $wsusServer -Port 8530
if ($testConnection.TcpTestSucceeded) {
  Set-ItemProperty -Path 'HKLM:\Software\Policies\Microsoft\Windows\WindowsUpdate' -Name WUServer -Value "http://${wsusServer}:8530" -Force
  Set-ItemProperty -Path 'HKLM:\Software\Policies\Microsoft\Windows\WindowsUpdate' -Name WUStatusServer -Value "http://${wsusServer}:8530" -Force
  Set-ItemProperty -Path 'HKLM:\Software\Policies\Microsoft\Windows\WindowsUpdate' -Name ElevateNonAdmins -Value 0 -Type DWord -Force
  Set-ItemProperty -Path 'HKLM:\Software\Policies\Microsoft\Windows\WindowsUpdate' -Name TargetGroupEnabled -Value 0 -Type DWord -Force
  Set-ItemProperty -Path 'HKLM:\Software\Policies\Microsoft\Windows\WindowsUpdate\AU' -Name UseWUServer -Value 1 -Type DWord -Force
}
`
)

var (
	// WindowsPatchMetadata contains default Windows metadata required for patch tests.
	WindowsPatchMetadata = map[string]string{
		"sysprep-specialize-script-ps1": WindowsWSUSSetupScript,
	}

	// DebianTargets contains all Debian test targets.
	DebianTargets = []OSTarget{
		{Name: "debian-12", Image: imageDebian12, MachineType: "e2-standard-2", Timeout: DefaultLinuxTimeout},
		{Name: "debian-13", Image: imageDebian13, MachineType: "e2-standard-2", Timeout: DefaultLinuxTimeout},
	}

	ubuntuTargets = []OSTarget{
		{Name: "ubuntu-2204-lts", Image: imageUbuntu2204, MachineType: "e2-standard-2", Timeout: DefaultLinuxTimeout},
		{Name: "ubuntu-2404-lts", Image: imageUbuntu2404, MachineType: "e2-standard-2", Timeout: DefaultLinuxTimeout},
	}

	// DebianBasedTargets contains all Debian-based (Debian, Ubuntu) test targets.
	DebianBasedTargets = concatOSTargets(DebianTargets, ubuntuTargets)

	// RHELBasedTargets contains all RHEL-based (RHEL, CentOS Stream, Rocky Linux) test targets.
	RHELBasedTargets = []OSTarget{
		{Name: "rhel-8", Image: imageRHEL8, MachineType: "e2-standard-4", Timeout: DefaultLinuxTimeout},
		{Name: "rhel-9", Image: imageRHEL9, MachineType: "e2-standard-4", Timeout: DefaultLinuxTimeout},
		{Name: "centos-stream-9", Image: imageCentOSStream9, MachineType: "e2-standard-4", Timeout: DefaultLinuxTimeout},
		{Name: "rocky-linux-8", Image: imageRockyLinux8, MachineType: "e2-standard-4", Timeout: DefaultLinuxTimeout},
		{Name: "rocky-linux-9", Image: imageRockyLinux9, MachineType: "e2-standard-4", Timeout: DefaultLinuxTimeout},
	}

	// SLESTargets contains all SUSE / openSUSE test targets.
	SLESTargets = []OSTarget{
		{Name: "sles-12", Image: imageSLES12, MachineType: "e2-standard-2", Timeout: DefaultLinuxTimeout},
		{Name: "sles-15", Image: imageSLES15, MachineType: "e2-standard-2", Timeout: DefaultLinuxTimeout},
		{Name: "opensuse-leap-15", Image: imageOpenSUSELeap, MachineType: "e2-standard-2", Timeout: DefaultLinuxTimeout},
	}

	// WindowsTargets contains all Windows Server test targets.
	WindowsTargets = []OSTarget{
		{Name: "windows-2016", Image: imageWindows2016, MachineType: "e2-standard-4", Timeout: DefaultWindowsTimeout, ExtraMetadata: WindowsPatchMetadata},
		{Name: "windows-2019", Image: imageWindows2019, MachineType: "e2-standard-4", Timeout: DefaultWindowsTimeout, ExtraMetadata: WindowsPatchMetadata},
		{Name: "windows-2022", Image: imageWindows2022, MachineType: "e2-standard-4", Timeout: DefaultWindowsTimeout, ExtraMetadata: WindowsPatchMetadata},
		{Name: "windows-2025", Image: imageWindows2025, MachineType: "e2-standard-4", Timeout: DefaultWindowsTimeout, ExtraMetadata: WindowsPatchMetadata},
		{Name: "windows-2025-core", Image: imageWindows2025Core, MachineType: "e2-standard-4", Timeout: DefaultWindowsTimeout, ExtraMetadata: WindowsPatchMetadata},
	}

	// COSTargets contains all Container-Optimized OS test targets.
	COSTargets = []OSTarget{
		{Name: "cos-stable", Image: imageCOSStable, MachineType: "e2-standard-2", Timeout: DefaultLinuxTimeout},
		{Name: "cos-beta", Image: imageCOSBeta, MachineType: "e2-standard-2", Timeout: DefaultLinuxTimeout},
		{Name: "cos-dev", Image: imageCOSDev, MachineType: "e2-standard-2", Timeout: DefaultLinuxTimeout},
	}

	// AllPatchableTargets contains all OS targets that support OS Patch management.
	AllPatchableTargets = concatOSTargets(DebianBasedTargets, RHELBasedTargets, SLESTargets, WindowsTargets)

	// AllTargets contains all supported OS targets across all families, including COS.
	AllTargets = concatOSTargets(AllPatchableTargets, COSTargets)
)

// OSTarget represents a standard VM image target for E2E tests.
type OSTarget struct {
	Name          string
	Image         string
	MachineType   string
	Timeout       time.Duration
	ExtraMetadata map[string]string
}

// withMetadata returns a copy of a single OSTarget with additional metadata merged in.
func (t OSTarget) withMetadata(metadata map[string]string) OSTarget {
	merged := make(map[string]string, len(t.ExtraMetadata)+len(metadata))
	for k, v := range t.ExtraMetadata {
		merged[k] = v
	}
	for k, v := range metadata {
		merged[k] = v
	}
	t.ExtraMetadata = merged
	return t
}

// WithTargetsMetadata accepts a slice of OSTarget and returns a new slice with additional metadata merged into each target.
func WithTargetsMetadata(targets []OSTarget, metadata map[string]string) []OSTarget {
	res := make([]OSTarget, len(targets))
	for i, t := range targets {
		res[i] = t.withMetadata(metadata)
	}
	return res
}

// FamilyMetadata defines metadata to be applied to each OS family.
type FamilyMetadata struct {
	DebianBased map[string]string
	RHELBased   map[string]string
	SLES        map[string]string
	Windows     map[string]string
}

// concatOSTargets concatenates multiple slices of OSTarget into a single slice.
func concatOSTargets(groups ...[]OSTarget) []OSTarget {
	var total []OSTarget
	for _, g := range groups {
		total = append(total, g...)
	}
	return total
}

// TargetsWithFamilyMetadata applies family-specific metadata to all OS target groups.
func TargetsWithFamilyMetadata(metadata FamilyMetadata) []OSTarget {
	return concatOSTargets(
		WithTargetsMetadata(DebianBasedTargets, metadata.DebianBased),
		WithTargetsMetadata(RHELBasedTargets, metadata.RHELBased),
		WithTargetsMetadata(SLESTargets, metadata.SLES),
		WithTargetsMetadata(WindowsTargets, metadata.Windows),
	)
}
