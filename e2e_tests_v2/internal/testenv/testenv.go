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

// Package testenv manages test execution lifecycle, VM provisioning, cleanup, and JUnit reporting.
package testenv

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GoogleCloudPlatform/osconfig/e2e_tests_v2/internal/config"
	"github.com/GoogleCloudPlatform/osconfig/e2e_tests_v2/internal/gcp"
	"github.com/GoogleCloudPlatform/osconfig/e2e_tests_v2/internal/junitxml"
	"github.com/GoogleCloudPlatform/osconfig/e2e_tests_v2/internal/scheduler"
	"github.com/google/uuid"
	"google.golang.org/api/osconfig/v1"
	osconfigv1beta "google.golang.org/api/osconfig/v1beta"
)

// Patch job completion states.
const (
	PatchJobStateSucceeded           = "SUCCEEDED"
	PatchJobStateCompletedWithErrors = "COMPLETED_WITH_ERRORS"
	PatchJobStateTimedOut            = "TIMED_OUT"
	PatchJobStateCanceled            = "CANCELED"
)

var (
	unsafeResourceName = regexp.MustCompile(`[^a-z0-9-]+`)

	globalMu      sync.Mutex
	globalSuite   *Suite
	globalInitErr error
)

// InstalledPackages represents packages collected by the agent and exported to guest attributes.
type InstalledPackages struct {
	Yum                []*PackageInfo        `json:"yum,omitempty"`
	Rpm                []*PackageInfo        `json:"rpm,omitempty"`
	Apt                []*PackageInfo        `json:"apt,omitempty"`
	Deb                []*PackageInfo        `json:"deb,omitempty"`
	Zypper             []*PackageInfo        `json:"zypper,omitempty"`
	COS                []*PackageInfo        `json:"cos,omitempty"`
	Gem                []*PackageInfo        `json:"gem,omitempty"`
	Pip                []*PackageInfo        `json:"pip,omitempty"`
	GooGet             []*PackageInfo        `json:"googet,omitempty"`
	WUA                []*WUAPackage         `json:"wua,omitempty"`
	QFE                []*QFEPackage         `json:"qfe,omitempty"`
	WindowsApplication []*WindowsApplication `json:"windowsApplication,omitempty"`
}

// PackageTypes returns a sorted list of all package manager types that have at least one installed package.
func (pkgs *InstalledPackages) PackageTypes() []string {
	if pkgs == nil {
		return nil
	}
	var types []string
	if len(pkgs.Deb) > 0 || len(pkgs.Apt) > 0 {
		types = append(types, "deb")
	}
	if len(pkgs.Rpm) > 0 || len(pkgs.Yum) > 0 {
		types = append(types, "rpm")
	}
	if len(pkgs.Zypper) > 0 {
		types = append(types, "zypper")
	}
	if len(pkgs.COS) > 0 {
		types = append(types, "cos")
	}
	if len(pkgs.GooGet) > 0 {
		types = append(types, "googet")
	}
	if len(pkgs.WUA) > 0 {
		types = append(types, "wua")
	}
	if len(pkgs.QFE) > 0 {
		types = append(types, "qfe")
	}
	if len(pkgs.Pip) > 0 {
		types = append(types, "pip")
	}
	if len(pkgs.Gem) > 0 {
		types = append(types, "gem")
	}
	sort.Strings(types)
	return types
}

// OSPackageTypes returns a sorted list of OS-level package manager types that have at least one installed package.
func (pkgs *InstalledPackages) OSPackageTypes() []string {
	if pkgs == nil {
		return nil
	}
	var types []string
	if len(pkgs.Deb) > 0 || len(pkgs.Apt) > 0 {
		types = append(types, "deb")
	}
	if len(pkgs.Rpm) > 0 || len(pkgs.Yum) > 0 {
		types = append(types, "rpm")
	}
	if len(pkgs.Zypper) > 0 {
		types = append(types, "zypper")
	}
	if len(pkgs.COS) > 0 {
		types = append(types, "cos")
	}
	if len(pkgs.GooGet) > 0 {
		types = append(types, "googet")
	}
	if len(pkgs.WUA) > 0 {
		types = append(types, "wua")
	}
	if len(pkgs.QFE) > 0 {
		types = append(types, "qfe")
	}
	sort.Strings(types)
	return types
}

// PackageInfo describes an installed package.
type PackageInfo struct {
	Name    string `json:"Name"`
	Arch    string `json:"Arch"`
	Version string `json:"Version"`
}

// WUAPackage describes a Windows Update Agent package.
type WUAPackage struct {
	Title string `json:"Title"`
}

// QFEPackage describes a Quick Fix Engineering package.
type QFEPackage struct {
	HotFixID string `json:"HotFixID"`
}

// WindowsApplication describes an installed Windows application from the registry.
type WindowsApplication struct {
	DisplayName    string         `json:"DisplayName"`
	DisplayVersion string         `json:"DisplayVersion"`
	Publisher      string         `json:"Publisher"`
	InstallDate    *osconfig.Date `json:"InstallDate,omitempty"`
}

// HasPackages checks if all packages with the given names exist in any package list.
func (pkgs *InstalledPackages) HasPackages(names ...string) bool {
	if pkgs == nil {
		return false
	}
	if len(names) == 0 {
		return true
	}
	installed := make(map[string]bool)
	for _, pkgName := range pkgs.AllPackageNames() {
		installed[strings.ToLower(strings.TrimSpace(pkgName))] = true
	}
	for _, name := range names {
		target := strings.ToLower(strings.TrimSpace(name))
		if !installed[target] {
			return false
		}
	}
	return true
}

// HasPackage checks if a package with the given name exists in any package list.
func (pkgs *InstalledPackages) HasPackage(name string) bool {
	return pkgs.HasPackages(name)
}

// GetPackageVersionIn returns the version of a package with the given name under a specific package manager,
// and a boolean indicating whether the package was found.
func (pkgs *InstalledPackages) GetPackageVersionIn(manager, name string) (string, bool) {
	if pkgs == nil {
		return "", false
	}
	target := strings.ToLower(strings.TrimSpace(name))
	var list []*PackageInfo
	switch strings.ToLower(strings.TrimSpace(manager)) {
	case "deb":
		list = append(list, pkgs.Deb...)
		list = append(list, pkgs.Apt...)
	case "rpm":
		list = append(list, pkgs.Rpm...)
		list = append(list, pkgs.Yum...)
	case "zypper":
		list = pkgs.Zypper
	case "cos":
		list = pkgs.COS
	case "googet":
		list = pkgs.GooGet
	case "pip":
		list = pkgs.Pip
	case "gem":
		list = pkgs.Gem
	}

	for _, p := range list {
		if p != nil && strings.ToLower(strings.TrimSpace(p.Name)) == target {
			return p.Version, true
		}
	}
	return "", false
}

// HasPackageIn checks if a package with the given name exists under a specific package manager.
func (pkgs *InstalledPackages) HasPackageIn(manager, name string) bool {
	_, ok := pkgs.GetPackageVersionIn(manager, name)
	return ok
}

// AllPackageNames returns all package names collected across all package managers.
func (pkgs *InstalledPackages) AllPackageNames() []string {
	if pkgs == nil {
		return nil
	}
	var names []string
	addNames := func(list []*PackageInfo) {
		for _, p := range list {
			if p != nil && p.Name != "" {
				names = append(names, p.Name)
			}
		}
	}

	addNames(pkgs.Deb)
	addNames(pkgs.Apt)
	addNames(pkgs.Rpm)
	addNames(pkgs.Yum)
	addNames(pkgs.Zypper)
	addNames(pkgs.COS)
	addNames(pkgs.GooGet)
	addNames(pkgs.Pip)
	addNames(pkgs.Gem)

	return names
}

// HasQFE returns true if there is at least one QFE package reported.
func (pkgs *InstalledPackages) HasQFE() bool {
	return pkgs != nil && len(pkgs.QFE) > 0
}

// HasWUA returns true if there is at least one WUA package reported.
func (pkgs *InstalledPackages) HasWUA() bool {
	return pkgs != nil && len(pkgs.WUA) > 0
}

// HasWindowsApplications checks if all Windows applications with the given display names exist in WindowsApplication.
func (pkgs *InstalledPackages) HasWindowsApplications(names ...string) bool {
	if pkgs == nil {
		return false
	}
	if len(names) == 0 {
		return true
	}
	installed := make(map[string]bool)
	for _, app := range pkgs.WindowsApplication {
		if app != nil && app.DisplayName != "" {
			installed[strings.ToLower(strings.TrimSpace(app.DisplayName))] = true
		}
	}
	for _, name := range names {
		target := strings.ToLower(strings.TrimSpace(name))
		if !installed[target] {
			return false
		}
	}
	return true
}

// ExtractInstalledPackages extracts installed package information from an OS Config Inventory object.
func ExtractInstalledPackages(inv *osconfig.Inventory) *InstalledPackages {
	if inv == nil {
		return nil
	}
	pkgs := &InstalledPackages{}
	for _, item := range inv.Items {
		pkg := item.InstalledPackage
		if pkg == nil {
			continue
		}
		if pkg.AptPackage != nil {
			pkgs.Deb = append(pkgs.Deb, &PackageInfo{
				Name:    pkg.AptPackage.PackageName,
				Arch:    pkg.AptPackage.Architecture,
				Version: pkg.AptPackage.Version,
			})
		}
		if pkg.YumPackage != nil {
			pkgs.Rpm = append(pkgs.Rpm, &PackageInfo{
				Name:    pkg.YumPackage.PackageName,
				Arch:    pkg.YumPackage.Architecture,
				Version: pkg.YumPackage.Version,
			})
		}
		if pkg.ZypperPackage != nil {
			pkgs.Zypper = append(pkgs.Zypper, &PackageInfo{
				Name:    pkg.ZypperPackage.PackageName,
				Arch:    pkg.ZypperPackage.Architecture,
				Version: pkg.ZypperPackage.Version,
			})
		}
		if pkg.CosPackage != nil {
			pkgs.COS = append(pkgs.COS, &PackageInfo{
				Name:    pkg.CosPackage.PackageName,
				Arch:    pkg.CosPackage.Architecture,
				Version: pkg.CosPackage.Version,
			})
		}
		if pkg.GoogetPackage != nil {
			pkgs.GooGet = append(pkgs.GooGet, &PackageInfo{
				Name:    pkg.GoogetPackage.PackageName,
				Arch:    pkg.GoogetPackage.Architecture,
				Version: pkg.GoogetPackage.Version,
			})
		}
		if pkg.WuaPackage != nil {
			pkgs.WUA = append(pkgs.WUA, &WUAPackage{
				Title: pkg.WuaPackage.Title,
			})
		}
		if pkg.QfePackage != nil {
			pkgs.QFE = append(pkgs.QFE, &QFEPackage{
				HotFixID: pkg.QfePackage.HotFixId,
			})
		}
		if pkg.WindowsApplication != nil {
			pkgs.WindowsApplication = append(pkgs.WindowsApplication, &WindowsApplication{
				DisplayName:    pkg.WindowsApplication.DisplayName,
				DisplayVersion: pkg.WindowsApplication.DisplayVersion,
				Publisher:      pkg.WindowsApplication.Publisher,
				InstallDate:    pkg.WindowsApplication.InstallDate,
			})
		}
	}
	return pkgs
}

// ExtractAvailablePackages extracts available package updates from an OS Config Inventory object.
func ExtractAvailablePackages(inv *osconfig.Inventory) *InstalledPackages {
	if inv == nil {
		return nil
	}
	pkgs := &InstalledPackages{}
	for _, item := range inv.Items {
		pkg := item.AvailablePackage
		if pkg == nil {
			continue
		}
		if pkg.AptPackage != nil {
			pkgs.Deb = append(pkgs.Deb, &PackageInfo{
				Name:    pkg.AptPackage.PackageName,
				Arch:    pkg.AptPackage.Architecture,
				Version: pkg.AptPackage.Version,
			})
		}
		if pkg.YumPackage != nil {
			pkgs.Rpm = append(pkgs.Rpm, &PackageInfo{
				Name:    pkg.YumPackage.PackageName,
				Arch:    pkg.YumPackage.Architecture,
				Version: pkg.YumPackage.Version,
			})
		}
		if pkg.ZypperPackage != nil {
			pkgs.Zypper = append(pkgs.Zypper, &PackageInfo{
				Name:    pkg.ZypperPackage.PackageName,
				Arch:    pkg.ZypperPackage.Architecture,
				Version: pkg.ZypperPackage.Version,
			})
		}
		if pkg.CosPackage != nil {
			pkgs.COS = append(pkgs.COS, &PackageInfo{
				Name:    pkg.CosPackage.PackageName,
				Arch:    pkg.CosPackage.Architecture,
				Version: pkg.CosPackage.Version,
			})
		}
		if pkg.GoogetPackage != nil {
			pkgs.GooGet = append(pkgs.GooGet, &PackageInfo{
				Name:    pkg.GoogetPackage.PackageName,
				Arch:    pkg.GoogetPackage.Architecture,
				Version: pkg.GoogetPackage.Version,
			})
		}
		if pkg.WuaPackage != nil {
			pkgs.WUA = append(pkgs.WUA, &WUAPackage{
				Title: pkg.WuaPackage.Title,
			})
		}
		if pkg.QfePackage != nil {
			pkgs.QFE = append(pkgs.QFE, &QFEPackage{
				HotFixID: pkg.QfePackage.HotFixId,
			})
		}
	}
	return pkgs
}

// DecodePackages decodes, decompresses, and unmarshals gzipped base64 JSON package data from guest attributes.
func DecodePackages(encoded string) (*InstalledPackages, error) {
	if strings.TrimSpace(encoded) == "" {
		return nil, fmt.Errorf("package data attribute is empty")
	}

	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("base64 decode: %w", err)
	}

	zr, err := gzip.NewReader(bytes.NewReader(decoded))
	if err != nil {
		return nil, fmt.Errorf("gzip reader: %w", err)
	}
	defer zr.Close()

	var buf bytes.Buffer
	if _, err := io.Copy(&buf, zr); err != nil {
		return nil, fmt.Errorf("decompress: %w", err)
	}

	var pkgs InstalledPackages
	if err := json.Unmarshal(buf.Bytes(), &pkgs); err != nil {
		return nil, fmt.Errorf("unmarshal JSON: %w", err)
	}

	return &pkgs, nil
}

// DecodeInstalledPackages decodes, decompresses, and unmarshals the InstalledPackages guest attribute.
func DecodeInstalledPackages(encoded string) (*InstalledPackages, error) {
	return DecodePackages(encoded)
}

// Suite contains process-scoped test dependencies.
type Suite struct {
	Config    config.Config
	Compute   *gcp.Client
	Scheduler *scheduler.Scheduler
	Reporter  *junitxml.Reporter
	RunID     string
}

// Init initializes the shared test suite with the given configuration.
func Init(cfg config.Config) error {
	globalMu.Lock()
	defer globalMu.Unlock()

	computeClient, err := gcp.NewClient(context.Background(), cfg)
	if err != nil {
		globalInitErr = err
		return err
	}

	sched, err := scheduler.New(cfg.MaxConcurrentVMs)
	if err != nil {
		globalInitErr = err
		return err
	}

	runID := time.Now().UTC().Format("20060102t150405z")

	globalSuite = &Suite{
		Config:    cfg,
		Compute:   computeClient,
		Scheduler: sched,
		Reporter:  junitxml.NewReporter(),
		RunID:     runID,
	}
	return nil
}

// Close writes the JUnit XML report to disk and cleans up suite resources.
func Close() error {
	globalMu.Lock()
	suite := globalSuite
	globalMu.Unlock()

	if suite == nil || suite.Reporter == nil || suite.Config.ArtifactFile == "" {
		return nil
	}
	return suite.Reporter.WriteToFile(suite.Config.ArtifactFile)
}

// Test manages resources and assertions for an individual test case.
type Test struct {
	t         *testing.T
	Suite     *Suite
	Context   context.Context
	AttemptID string
	TestName  string
	Project   string
	Zone      string
	failures  []string
}

// New creates and initializes a Test environment for the calling test.
// If timeout is > 0, it overrides the suite's configured TestTimeout.
func New(t *testing.T, timeout time.Duration) *Test {
	t.Helper()

	globalMu.Lock()
	suite := globalSuite
	initErr := globalInitErr
	globalMu.Unlock()

	if initErr != nil {
		t.Fatalf("test initialization failed: %v", initErr)
	}
	if suite == nil {
		cfg, err := config.Load()
		if err != nil {
			t.Fatalf("load config: %v", err)
		}
		if err := Init(cfg); err != nil {
			t.Fatalf("init test: %v", err)
		}
		globalMu.Lock()
		suite = globalSuite
		globalMu.Unlock()
	}

	acquireCtx, acquireCancel := context.WithTimeout(context.Background(), suite.Config.TestTimeout)
	defer acquireCancel()

	lease, err := suite.Scheduler.Acquire(acquireCtx)
	if err != nil {
		t.Fatalf("acquire capacity lease: %v", err)
	}
	t.Cleanup(lease.Release)

	testTimeout := suite.Config.TestTimeout
	if timeout > 0 {
		testTimeout = timeout
	}

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	t.Cleanup(cancel)

	attemptID := uuid.NewString()[:8]

	test := &Test{
		t:         t,
		Suite:     suite,
		Context:   ctx,
		AttemptID: attemptID,
		TestName:  t.Name(),
		Project:   suite.Config.Project,
		Zone:      suite.Config.Zone,
	}

	start := time.Now()
	t.Cleanup(func() {
		duration := time.Since(start)
		suiteName := strings.Split(t.Name(), "/")[0]
		var failureMsg string
		if t.Failed() {
			if len(test.failures) > 0 {
				failureMsg = strings.Join(test.failures, "\n")
			} else {
				failureMsg = "test failed"
			}
		}
		suite.Reporter.Record(suiteName, t.Name(), "e2etests_test", duration, failureMsg, t.Skipped(), "")
	})

	return test
}

// Step executes a named phase of the test, recording timing and logging execution.
func (test *Test) Step(name string, fn func(ctx context.Context) error) {
	test.t.Helper()

	test.t.Logf("=== STEP: %s ===", name)
	start := time.Now()

	defer func() {
		if r := recover(); r != nil {
			elapsed := time.Since(start).Round(time.Millisecond)
			errMsg := fmt.Sprintf("step %q panicked after %s: %v\n%s", name, elapsed, r, debug.Stack())
			test.failures = append(test.failures, errMsg)
			test.t.Fatalf("%s", errMsg)
		}
	}()

	err := fn(test.Context)
	elapsed := time.Since(start).Round(time.Millisecond)

	if err != nil {
		errMsg := fmt.Sprintf("step %q failed after %s: %v", name, elapsed, err)
		test.failures = append(test.failures, errMsg)
		test.t.Fatalf("%s", errMsg)
	}

	test.t.Logf("--- STEP PASSED: %s (%s) ---", name, elapsed)
}

// CreateVM provisions a new isolated Compute Engine instance and registers cleanup.
func (test *Test) CreateVM(image, machineType string, customMetadata map[string]string) (*gcp.VM, error) {
	test.t.Helper()

	name := resourceName(test.Suite.RunID, test.TestName, test.AttemptID)
	planned := gcp.VM{
		Project: test.Project,
		Zone:    test.Zone,
		Name:    name,
	}

	// Register serial output recording and idempotent VM deletion on test cleanup
	test.t.Cleanup(func() {
		diagCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		serial, err := test.Suite.Compute.SerialOutput(diagCtx, planned.Project, planned.Zone, planned.Name)
		artDir := filepath.Dir(test.Suite.Config.ArtifactFile)
		if err == nil && serial != "" && artDir != "" && artDir != "." {
			_ = os.MkdirAll(artDir, 0o755)
			logFile := filepath.Join(artDir, fmt.Sprintf("%s-serial.log", planned.Name))
			_ = os.WriteFile(logFile, []byte(serial), 0o644)
		} else if err == nil && serial != "" {
			logFile := fmt.Sprintf("%s-serial.log", planned.Name)
			_ = os.WriteFile(logFile, []byte(serial), 0o644)
		}

		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), test.Suite.Config.CleanupTimeout)
		defer cleanupCancel()
		if err := test.Suite.Compute.DeleteVM(cleanupCtx, planned.Project, planned.Zone, planned.Name); err != nil {
			test.t.Errorf("cleanup instance %s/%s/%s: %v", planned.Project, planned.Zone, planned.Name, err)
		}
	})

	metadata := map[string]string{
		"enable-osconfig":            "true",
		"enable-guest-attributes":    "true",
		"osconfig-disabled-features": "tasks,guestpolicies",
		"osconfig-poll-interval":     "1",
	}

	scriptKey, scriptContent := gcp.DefaultStartupScript(image)
	metadata[scriptKey] = scriptContent
	maps.Copy(metadata, customMetadata)

	if machineType == "" {
		machineType = "e2-standard-2"
	}

	request := gcp.VMRequest{
		Project:        planned.Project,
		Zone:           planned.Zone,
		Name:           planned.Name,
		Image:          image,
		MachineType:    machineType,
		Network:        test.Suite.Config.Network,
		Subnetwork:     test.Suite.Config.Subnetwork,
		ServiceAccount: test.Suite.Config.ServiceAccount,
		Metadata:       metadata,
		Labels: map[string]string{
			"name":        labelValue(planned.Name),
			"e2e-run":     labelValue(test.Suite.RunID),
			"e2e-test":    labelValue(test.TestName),
			"e2e-attempt": labelValue(test.AttemptID),
		},
	}

	test.t.Logf("Creating VM %q (image: %s, zone: %s)", planned.Name, image, planned.Zone)
	vm, err := test.Suite.Compute.CreateVM(test.Context, request)
	if err != nil {
		return nil, err
	}

	return vm, nil
}

// WaitForInventory polls the public OS Config API until inventory is reported for the instance.
func (test *Test) WaitForInventory(vm *gcp.VM) (*osconfig.Inventory, error) {
	test.t.Helper()

	test.t.Logf("Waiting for OS inventory to be reported on %q", vm.Name)

	var result *osconfig.Inventory
	err := gcp.PollUntil(test.Context, test.Suite.Config.PollInterval, fmt.Sprintf("inventory on %s", vm.Name), func(ctx context.Context) (string, bool, error) {
		inv, err := test.Suite.Compute.GetInventory(ctx, vm.Project, vm.Zone, vm.Name, "FULL")
		if err != nil {
			if gcp.IsNotFound(err) || gcp.IsTransientComputeError(err) {
				return fmt.Sprintf("inventory not yet published (%v)", err), false, nil
			}
			return "", false, fmt.Errorf("failed to read inventory: %w", err)
		}

		if inv == nil || inv.OsInfo == nil || strings.TrimSpace(inv.OsInfo.Hostname) == "" {
			return "inventory OsInfo not yet populated", false, nil
		}

		result = inv
		return fmt.Sprintf("Hostname=%s ShortName=%s Items=%d", inv.OsInfo.Hostname, inv.OsInfo.ShortName, len(inv.Items)), true, nil
	})
	if err != nil {
		return nil, err
	}

	return result, nil
}

// CreateOSPolicyAssignment creates an OS Config v1 OSPolicyAssignment targeting the given VM and registers automatic cleanup.
func (test *Test) CreateOSPolicyAssignment(vm *gcp.VM, assignment *osconfig.OSPolicyAssignment) error {
	test.t.Helper()

	if assignment.Name == "" {
		assignment.Name = vm.Name
	}
	fullName := fmt.Sprintf("projects/%s/locations/%s/osPolicyAssignments/%s", test.Project, test.Zone, path.Base(assignment.Name))
	test.t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), test.Suite.Config.CleanupTimeout)
		defer cancel()
		if err := test.Suite.Compute.DeleteOSPolicyAssignment(cleanupCtx, fullName); err != nil {
			test.t.Errorf("cleanup os policy assignment %s: %v", fullName, err)
		}
	})

	test.t.Logf("Creating OSPolicyAssignment %q for VM %q", assignment.Name, vm.Name)
	return test.Suite.Compute.CreateOSPolicyAssignment(test.Context, test.Project, test.Zone, assignment)
}

// UpdateOSPolicyAssignment updates an existing OS Config v1 OSPolicyAssignment targeting the given VM and waits for the rollout.
func (test *Test) UpdateOSPolicyAssignment(vm *gcp.VM, assignment *osconfig.OSPolicyAssignment) error {
	test.t.Helper()

	if assignment.Name == "" {
		assignment.Name = vm.Name
	}
	test.t.Logf("Updating OSPolicyAssignment %q for VM %q", assignment.Name, vm.Name)
	return test.Suite.Compute.UpdateOSPolicyAssignment(test.Context, test.Project, test.Zone, assignment)
}

const osPolicyStateCompliant = "COMPLIANT"

// isOSPolicyAssignmentReportCompliant checks that the report contains wantCompliances policies and all OS policies and their resources are COMPLIANT.
func isOSPolicyAssignmentReportCompliant(rep *osconfig.OSPolicyAssignmentReport, wantCompliances int) (string, bool) {
	if rep == nil || len(rep.OsPolicyCompliances) != wantCompliances {
		got := 0
		if rep != nil {
			got = len(rep.OsPolicyCompliances)
		}
		return fmt.Sprintf("waiting for %d os policy compliances, got %d", wantCompliances, got), false
	}

	for _, comp := range rep.OsPolicyCompliances {
		if comp.ComplianceState != osPolicyStateCompliant {
			return fmt.Sprintf("os policy %q in state %s (reason: %s)", comp.OsPolicyId, comp.ComplianceState, comp.ComplianceStateReason), false
		}
		if len(comp.OsPolicyResourceCompliances) == 0 {
			return fmt.Sprintf("os policy %q resource compliances not yet populated", comp.OsPolicyId), false
		}
		for _, res := range comp.OsPolicyResourceCompliances {
			if res.ComplianceState != osPolicyStateCompliant {
				return fmt.Sprintf("os policy %q resource %q in state %s", comp.OsPolicyId, res.OsPolicyResourceId, res.ComplianceState), false
			}
		}
	}

	return "all os policies COMPLIANT", true
}

// WaitForOSPolicyCompliance polls the OS policy assignment report until all OS policies and resources are COMPLIANT.
func (test *Test) WaitForOSPolicyCompliance(vm *gcp.VM, wantCompliances int) error {
	test.t.Helper()

	assignmentID := vm.Name
	test.t.Logf("Waiting for OSPolicyAssignment %q compliance on %q (wantCompliances=%d)", assignmentID, vm.Name, wantCompliances)

	return gcp.PollUntil(test.Context, test.Suite.Config.PollInterval, fmt.Sprintf("os policy compliance for %s on %s", assignmentID, vm.Name), func(ctx context.Context) (string, bool, error) {
		rep, err := test.Suite.Compute.GetOSPolicyAssignmentReport(ctx, vm.Project, vm.Zone, vm.Name, assignmentID)
		if err != nil {
			if gcp.IsNotFound(err) || gcp.IsTransientComputeError(err) {
				return fmt.Sprintf("report not yet available (%v)", err), false, nil
			}
			return "", false, fmt.Errorf("failed to read os policy assignment report: %w", err)
		}

		msg, ok := isOSPolicyAssignmentReportCompliant(rep, wantCompliances)
		return msg, ok, nil
	})
}

// WaitForPackages polls the OS Config Inventory API until all wantInstalled packages are present
// and all wantRemoved packages are absent.
func (test *Test) WaitForPackages(vm *gcp.VM, wantInstalled, wantRemoved []string) error {
	test.t.Helper()

	test.t.Logf("Waiting for inventory packages on %q (wantInstalled=%v, wantRemoved=%v)", vm.Name, wantInstalled, wantRemoved)

	return gcp.PollUntil(test.Context, test.Suite.Config.PollInterval, fmt.Sprintf("inventory packages on %s", vm.Name), func(ctx context.Context) (string, bool, error) {
		inv, err := test.Suite.Compute.GetInventory(ctx, vm.Project, vm.Zone, vm.Name, "FULL")
		if err != nil {
			if gcp.IsNotFound(err) || gcp.IsTransientComputeError(err) {
				return fmt.Sprintf("inventory not yet published (%v)", err), false, nil
			}
			return "", false, fmt.Errorf("failed to read inventory: %w", err)
		}

		pkgs := ExtractInstalledPackages(inv)
		if pkgs == nil || len(pkgs.AllPackageNames()) == 0 {
			return "installed packages not yet populated in inventory", false, nil
		}

		for _, pkg := range wantInstalled {
			if !pkgs.HasPackage(pkg) {
				return fmt.Sprintf("package %q not yet installed in inventory", pkg), false, nil
			}
		}
		for _, pkg := range wantRemoved {
			if pkgs.HasPackage(pkg) {
				return fmt.Sprintf("package %q still present in inventory", pkg), false, nil
			}
		}

		return fmt.Sprintf("verified packages (installed=%v, removed=%v)", wantInstalled, wantRemoved), true, nil
	})
}

// ExecutePatchJob starts an OS Config PatchJob in the test project.
func (test *Test) ExecutePatchJob(req *osconfig.ExecutePatchJobRequest) (*osconfig.PatchJob, error) {
	test.t.Helper()

	test.t.Logf("Executing PatchJob in project %q (filter: %+v)", test.Project, req.InstanceFilter)
	return test.Suite.Compute.ExecutePatchJob(test.Context, test.Project, req)
}

// WaitForPatchJob polls the OS Config API until the specified PatchJob finishes and verifies that at least one instance succeeded.
func (test *Test) WaitForPatchJob(jobName string) (*osconfig.PatchJob, error) {
	test.t.Helper()

	test.t.Logf("Waiting for PatchJob %q to complete", jobName)

	var result *osconfig.PatchJob
	err := gcp.PollUntil(test.Context, test.Suite.Config.PollInterval, fmt.Sprintf("patch job %s", jobName), func(ctx context.Context) (string, bool, error) {
		job, err := test.Suite.Compute.GetPatchJob(ctx, jobName)
		if err != nil {
			if gcp.IsTransientComputeError(err) {
				return fmt.Sprintf("transient error fetching patch job (%v)", err), false, nil
			}
			return "", false, err
		}

		if isPatchJobFailureState(job.State) {
			details := test.extractPatchJobFailureDetails(ctx, jobName)
			return "", false, fmt.Errorf("patch job %s failed with state %s (error: %q, instance details: [%s])",
				jobName, job.State, job.ErrorMessage, strings.Join(details, "; "))
		}

		if job.State == PatchJobStateSucceeded {
			summary := job.InstanceDetailsSummary
			if summary == nil || (summary.SucceededInstanceCount < 1 && summary.SucceededRebootRequiredInstanceCount < 1) {
				return "", false, fmt.Errorf("patch job %s completed with no instances patched (summary: %+v)", jobName, summary)
			}
			result = job
			return fmt.Sprintf("state=%s succeeded=%d rebootRequired=%d", job.State, summary.SucceededInstanceCount, summary.SucceededRebootRequiredInstanceCount), true, nil
		}

		return fmt.Sprintf("state=%s percentComplete=%.1f%%", job.State, job.PercentComplete), false, nil
	})
	if err != nil {
		return nil, err
	}

	return result, nil
}

func (test *Test) extractPatchJobFailureDetails(ctx context.Context, jobName string) []string {
	details, err := test.Suite.Compute.ListPatchJobInstanceDetails(ctx, jobName)
	if err != nil {
		return []string{fmt.Sprintf("failed to list instance details: %v", err)}
	}
	var detailStrings []string
	for _, d := range details {
		detailStrings = append(detailStrings, fmt.Sprintf("%s: state=%s failure=%q", d.Name, d.State, d.FailureReason))
	}
	return detailStrings
}

func isPatchJobFailureState(state string) bool {
	return state == PatchJobStateCompletedWithErrors || state == PatchJobStateTimedOut || state == PatchJobStateCanceled
}

// CreateGuestPolicy creates an OS Config v1beta GuestPolicy targeting the given VM and registers automatic cleanup on test completion.
func (test *Test) CreateGuestPolicy(vm *gcp.VM, policy *osconfigv1beta.GuestPolicy) error {
	test.t.Helper()

	policyID := vm.Name
	if policy.Assignment == nil {
		policy.Assignment = &osconfigv1beta.Assignment{
			InstanceNamePrefixes: []string{vm.Name},
		}
	}
	policyName := fmt.Sprintf("projects/%s/guestPolicies/%s", test.Project, policyID)

	test.t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), test.Suite.Config.CleanupTimeout)
		defer cancel()
		if err := test.Suite.Compute.DeleteGuestPolicy(cleanupCtx, policyName); err != nil {
			test.t.Errorf("failed to cleanup guest policy %s: %v", policyName, err)
		}
	})

	test.t.Logf("Creating GuestPolicy %q in project %q for VM %q", policyID, test.Project, vm.Name)
	_, err := test.Suite.Compute.CreateGuestPolicy(test.Context, test.Project, policyID, policy)
	return err
}

// WaitForPackageInManager polls the OS Config Inventory API until pkgName is reported as installed under the specified package manager.
func (test *Test) WaitForPackageInManager(vm *gcp.VM, manager, pkgName string) error {
	test.t.Helper()

	test.t.Logf("Waiting for package %q (%s) to be installed and reported in inventory on %q", pkgName, manager, vm.Name)

	return gcp.PollUntil(test.Context, test.Suite.Config.PollInterval, fmt.Sprintf("package %q installed on %s", pkgName, vm.Name), func(ctx context.Context) (string, bool, error) {
		inv, err := test.Suite.Compute.GetInventory(ctx, vm.Project, vm.Zone, vm.Name, "FULL")
		if err != nil {
			if gcp.IsNotFound(err) || gcp.IsTransientComputeError(err) {
				return fmt.Sprintf("inventory not yet published (%v)", err), false, nil
			}
			return "", false, fmt.Errorf("failed to read inventory: %w", err)
		}

		pkgs := ExtractInstalledPackages(inv)
		if pkgs == nil || !pkgs.HasPackageIn(manager, pkgName) {
			return fmt.Sprintf("package %q not yet in %s inventory (total items: %d)", pkgName, manager, len(inv.Items)), false, nil
		}

		return fmt.Sprintf("package %q installed under %s", pkgName, manager), true, nil
	})
}

type versionPredicate func(version string) error

func (test *Test) waitForPackageVersion(vm *gcp.VM, manager, pkgName, desc string, predicate versionPredicate) (*osconfig.Inventory, error) {
	test.t.Helper()

	test.t.Logf("Waiting for package %q (%s) %s on %q", pkgName, manager, desc, vm.Name)

	var result *osconfig.Inventory
	err := gcp.PollUntil(test.Context, test.Suite.Config.PollInterval, fmt.Sprintf("package %q %s on %s", pkgName, desc, vm.Name), func(ctx context.Context) (string, bool, error) {
		inv, err := test.Suite.Compute.GetInventory(ctx, vm.Project, vm.Zone, vm.Name, "FULL")
		if err != nil {
			if gcp.IsNotFound(err) || gcp.IsTransientComputeError(err) {
				return fmt.Sprintf("inventory not yet published (%v)", err), false, nil
			}
			return "", false, fmt.Errorf("read inventory: %w", err)
		}

		pkgs := ExtractInstalledPackages(inv)
		version, ok := pkgs.GetPackageVersionIn(manager, pkgName)
		if !ok {
			return fmt.Sprintf("package %q not yet in %s inventory (total items: %d)", pkgName, manager, len(inv.Items)), false, nil
		}
		if err := predicate(version); err != nil {
			return err.Error(), false, nil
		}

		result = inv
		return fmt.Sprintf("package %q installed with version %q", pkgName, version), true, nil
	})
	if err != nil {
		return nil, err
	}

	return result, nil
}

// WaitForPackageVersion polls the OS Config Inventory API until pkgName is installed under manager with wantVersion.
func (test *Test) WaitForPackageVersion(vm *gcp.VM, manager, pkgName, wantVersion string) (*osconfig.Inventory, error) {
	test.t.Helper()
	return test.waitForPackageVersion(vm, manager, pkgName, fmt.Sprintf("version %q", wantVersion), func(version string) error {
		if version != wantVersion {
			return fmt.Errorf("package %q has version %q, want %q", pkgName, version, wantVersion)
		}
		return nil
	})
}

// WaitForPackageVersionChanged polls the OS Config Inventory API until pkgName is installed under manager with a version that differs from oldVersion.
func (test *Test) WaitForPackageVersionChanged(vm *gcp.VM, manager, pkgName, oldVersion string) (*osconfig.Inventory, error) {
	test.t.Helper()
	return test.waitForPackageVersion(vm, manager, pkgName, fmt.Sprintf("version changed from %q", oldVersion), func(version string) error {
		if version == oldVersion {
			return fmt.Errorf("package %q still at old version %q", pkgName, version)
		}
		return nil
	})
}

// GetSerialOutput returns the instance's serial port 1 output.
func (test *Test) GetSerialOutput(vm *gcp.VM) (string, error) {
	test.t.Helper()
	return test.Suite.Compute.SerialOutput(test.Context, vm.Project, vm.Zone, vm.Name)
}

// WaitForGuestAttribute polls the instance until the guest attribute at queryPath is present.
func (test *Test) WaitForGuestAttribute(vm *gcp.VM, queryPath string) error {
	test.t.Helper()

	test.t.Logf("Waiting for guest attribute %q on %q", queryPath, vm.Name)

	return gcp.PollUntil(test.Context, test.Suite.Config.PollInterval, fmt.Sprintf("guest attribute %s on %s", queryPath, vm.Name), func(ctx context.Context) (string, bool, error) {
		entries, err := test.Suite.Compute.GetGuestAttributes(ctx, vm.Project, vm.Zone, vm.Name, queryPath)
		if err != nil {
			if gcp.IsNotFound(err) || gcp.IsTransientComputeError(err) {
				return fmt.Sprintf("guest attribute %q not yet present (%v)", queryPath, err), false, nil
			}
			return "", false, fmt.Errorf("read guest attribute %q: %w", queryPath, err)
		}
		if len(entries) == 0 {
			return fmt.Sprintf("guest attribute %q empty", queryPath), false, nil
		}
		return fmt.Sprintf("found %d entries (first value=%q)", len(entries), entries[0].Value), true, nil
	})
}

// AddMetadata updates or adds metadata items on the given VM.
func (test *Test) AddMetadata(vm *gcp.VM, metadata map[string]string) error {
	test.t.Helper()
	test.t.Logf("Updating metadata on VM %q", vm.Name)
	return test.Suite.Compute.AddInstanceMetadata(test.Context, vm.Project, vm.Zone, vm.Name, metadata)
}
func resourceName(runID, testName, attempt string) string {
	base := labelValue(fmt.Sprintf("inv-%s-%s", runID, testName))
	if len(base) > 53 {
		base = strings.Trim(base[:53], "-")
	}
	return strings.Trim(fmt.Sprintf("%s-%s", base, attempt), "-")
}

func labelValue(value string) string {
	value = strings.ToLower(value)
	value = unsafeResourceName.ReplaceAllString(value, "-")
	value = strings.Trim(value, "-")
	if value == "" {
		value = "unknown"
	}
	if len(value) > 63 {
		value = strings.Trim(value[:63], "-")
	}
	return value
}
