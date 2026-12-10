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

// Package gcp provides Compute Engine operations for E2E tests.
package gcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/GoogleCloudPlatform/osconfig/e2e_tests_v2/internal/config"
	"golang.org/x/sync/semaphore"
	"google.golang.org/api/compute/v1"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
	"google.golang.org/api/osconfig/v1"
	osconfigv1beta "google.golang.org/api/osconfig/v1beta"
)

const (
	guestPolicyConcurrencyLimit = 5
	osPolicyCreateMinInterval   = 3 * time.Second
)

// VM represents an active or planned Compute Engine instance.
type VM struct {
	Project string
	Zone    string
	Name    string
	ID      uint64
}

// VMRequest contains settings needed to create a test VM.
type VMRequest struct {
	Project        string
	Zone           string
	Name           string
	Image          string
	MachineType    string
	Network        string
	Subnetwork     string
	ServiceAccount string
	Metadata       map[string]string
	Labels         map[string]string
}

// Client manages GCP API clients for Compute Engine and OS Config.
type Client struct {
	compute      *compute.Service
	osconfig     *osconfig.Service
	osconfigBeta *osconfigv1beta.Service
	pollInterval time.Duration
	// guestPolicySem limits concurrent OS Config v1beta GuestPolicy creations across concurrent tests
	// to avoid exceeding the project-level API mutation rate limits (QPS) and backend transaction conflicts.
	guestPolicySem *semaphore.Weighted
	// osPolicyCreateMu paces OS Config v1 OSPolicyAssignment creations to avoid 429 rateLimitExceeded bursts.
	osPolicyCreateMu   sync.Mutex
	nextOSPolicyCreate time.Time
}

// NewClient initializes the Compute Engine and OS Config API clients using Application Default Credentials.
func NewClient(ctx context.Context, cfg config.Config) (*Client, error) {
	var opts []option.ClientOption
	computeService, err := compute.NewService(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("failed to create compute service: %w", err)
	}
	osconfigService, err := osconfig.NewService(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("failed to create osconfig service: %w", err)
	}
	osconfigBetaService, err := osconfigv1beta.NewService(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("failed to create osconfig v1beta service: %w", err)
	}

	return &Client{
		compute:        computeService,
		osconfig:       osconfigService,
		osconfigBeta:   osconfigBetaService,
		pollInterval:   cfg.PollInterval,
		guestPolicySem: semaphore.NewWeighted(guestPolicyConcurrencyLimit),
	}, nil
}

// CreateVM creates a Compute Engine instance and waits for the zonal insert operation to finish.
func (c *Client) CreateVM(ctx context.Context, req VMRequest) (*VM, error) {
	var metadata []*compute.MetadataItems
	for k, v := range req.Metadata {
		val := v
		metadata = append(metadata, &compute.MetadataItems{
			Key:   k,
			Value: &val,
		})
	}

	networkInterface := &compute.NetworkInterface{
		AccessConfigs: []*compute.AccessConfig{
			{
				Type: "ONE_TO_ONE_NAT",
				Name: "External NAT",
			},
		},
	}
	if req.Network != "" {
		networkInterface.Network = req.Network
	}
	if req.Subnetwork != "" {
		networkInterface.Subnetwork = req.Subnetwork
	}

	instance := &compute.Instance{
		Name:        req.Name,
		MachineType: fmt.Sprintf("zones/%s/machineTypes/%s", req.Zone, req.MachineType),
		Labels:      req.Labels,
		Metadata:    &compute.Metadata{Items: metadata},
		NetworkInterfaces: []*compute.NetworkInterface{
			networkInterface,
		},
		Disks: []*compute.AttachedDisk{{
			AutoDelete: true,
			Boot:       true,
			InitializeParams: &compute.AttachedDiskInitializeParams{
				SourceImage: req.Image,
			},
		}},
		ServiceAccounts: []*compute.ServiceAccount{{
			Email:  req.ServiceAccount,
			Scopes: []string{compute.CloudPlatformScope},
		}},
	}

	var op *compute.Operation
	retried := false
	err := PollUntil(ctx, c.pollInterval, fmt.Sprintf("insert instance %s", req.Name), func(ctx context.Context) (string, bool, error) {
		var insertErr error
		op, insertErr = c.compute.Instances.Insert(req.Project, req.Zone, instance).Context(ctx).Do()
		if insertErr == nil {
			return "inserted", true, nil
		}
		if retried && isHTTPStatus(insertErr, http.StatusConflict) {
			op = nil
			return "instance already exists after retry", true, nil
		}
		if IsTransientComputeError(insertErr) {
			retried = true
			return fmt.Sprintf("transient insert error: %v", insertErr), false, nil
		}
		return "", false, insertErr
	})
	if err != nil {
		return nil, fmt.Errorf("insert instance %s/%s/%s: %w", req.Project, req.Zone, req.Name, err)
	}

	if op != nil {
		if err := c.waitZoneOperation(ctx, req.Project, req.Zone, op.Name); err != nil {
			return nil, fmt.Errorf("create instance %s: %w", req.Name, err)
		}
	}

	created, err := c.compute.Instances.Get(req.Project, req.Zone, req.Name).Context(ctx).Do()
	if err != nil {
		return nil, fmt.Errorf("get created instance %s: %w", req.Name, err)
	}

	return &VM{
		Project: req.Project,
		Zone:    req.Zone,
		Name:    req.Name,
		ID:      created.Id,
	}, nil
}

// DeleteVM idempotently deletes a VM and waits for completion.
func (c *Client) DeleteVM(ctx context.Context, project, zone, name string) error {
	op, err := c.compute.Instances.Delete(project, zone, name).Context(ctx).Do()
	if IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("delete instance %s/%s/%s: %w", project, zone, name, err)
	}
	if err := c.waitZoneOperation(ctx, project, zone, op.Name); err != nil {
		return fmt.Errorf("wait for instance %s deletion: %w", name, err)
	}
	return nil
}

// SerialOutput retrieves serial port 1 output from the VM.
func (c *Client) SerialOutput(ctx context.Context, project, zone, name string) (string, error) {
	output, err := c.compute.Instances.GetSerialPortOutput(project, zone, name).Port(1).Start(0).Context(ctx).Do()
	if err != nil {
		return "", fmt.Errorf("get serial output for %s: %w", name, err)
	}
	return output.Contents, nil
}

// GetInventory retrieves the OS Config inventory for an instance using the public OS Config API.
func (c *Client) GetInventory(ctx context.Context, project, zone, instance, view string) (*osconfig.Inventory, error) {
	name := fmt.Sprintf("projects/%s/locations/%s/instances/%s/inventory", project, zone, instance)
	call := c.osconfig.Projects.Locations.Instances.Inventories.Get(name).Context(ctx)
	if view != "" {
		call = call.View(view)
	}
	return call.Do()
}

// ExecutePatchJob starts a new OS Config PatchJob in the specified project.
func (c *Client) ExecutePatchJob(ctx context.Context, project string, req *osconfig.ExecutePatchJobRequest) (*osconfig.PatchJob, error) {
	parent := fmt.Sprintf("projects/%s", project)
	job, err := c.osconfig.Projects.PatchJobs.Execute(parent, req).Context(ctx).Do()
	if err != nil {
		return nil, fmt.Errorf("failed to execute patch job in %s: %w", project, err)
	}
	return job, nil
}

// GetPatchJob retrieves the current status of an OS Config PatchJob by its resource name.
func (c *Client) GetPatchJob(ctx context.Context, name string) (*osconfig.PatchJob, error) {
	job, err := c.osconfig.Projects.PatchJobs.Get(name).Context(ctx).Do()
	if err != nil {
		return nil, fmt.Errorf("failed to get patch job %s: %w", name, err)
	}
	return job, nil
}

// ListPatchJobInstanceDetails retrieves the per-instance execution details for an OS Config PatchJob.
func (c *Client) ListPatchJobInstanceDetails(ctx context.Context, parent string) ([]*osconfig.PatchJobInstanceDetails, error) {
	var details []*osconfig.PatchJobInstanceDetails
	err := c.osconfig.Projects.PatchJobs.InstanceDetails.List(parent).Pages(ctx, func(page *osconfig.ListPatchJobInstanceDetailsResponse) error {
		details = append(details, page.PatchJobInstanceDetails...)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("failed to list patch job instance details for %s: %w", parent, err)
	}
	return details, nil
}

// CreateGuestPolicy creates an OS Config v1beta GuestPolicy in the specified project.
// It acquires guestPolicySem to limit concurrent creations across parallel tests and avoid project-level QPS rate limits.
func (c *Client) CreateGuestPolicy(ctx context.Context, project, policyID string, policy *osconfigv1beta.GuestPolicy) (*osconfigv1beta.GuestPolicy, error) {
	if c.guestPolicySem != nil {
		if err := c.guestPolicySem.Acquire(ctx, 1); err != nil {
			return nil, fmt.Errorf("failed to acquire guest policy semaphore: %w", err)
		}
		defer c.guestPolicySem.Release(1)
	}

	parent := fmt.Sprintf("projects/%s", project)
	created, err := c.osconfigBeta.Projects.GuestPolicies.Create(parent, policy).GuestPolicyId(policyID).Context(ctx).Do()
	if err != nil {
		return nil, fmt.Errorf("failed to create guest policy %s in %s: %w", policyID, parent, err)
	}
	return created, nil
}

// DeleteGuestPolicy deletes an OS Config v1beta GuestPolicy by its full resource name.
func (c *Client) DeleteGuestPolicy(ctx context.Context, name string) error {
	_, err := c.osconfigBeta.Projects.GuestPolicies.Delete(name).Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("failed to delete guest policy %s: %w", name, err)
	}
	return nil
}

func (c *Client) waitZoneOperation(ctx context.Context, project, zone, name string) error {
	var completed *compute.Operation
	err := PollUntil(ctx, c.pollInterval, fmt.Sprintf("zonal operation %s", name), func(ctx context.Context) (string, bool, error) {
		op, err := c.compute.ZoneOperations.Get(project, zone, name).Context(ctx).Do()
		if err != nil {
			if IsTransientComputeError(err) {
				return fmt.Sprintf("transient operation read: %v", err), false, nil
			}
			return "", false, err
		}
		if op.Status != "DONE" {
			return fmt.Sprintf("status=%s progress=%d", op.Status, op.Progress), false, nil
		}
		completed = op
		return "status=DONE", true, nil
	})
	if err != nil {
		return err
	}
	if completed.Error != nil && len(completed.Error.Errors) > 0 {
		var messages []string
		for _, item := range completed.Error.Errors {
			messages = append(messages, fmt.Sprintf("%s: %s", item.Code, item.Message))
		}
		return fmt.Errorf("operation %s failed: %s", name, strings.Join(messages, "; "))
	}
	return nil
}

// IsNotFound reports whether err is an HTTP 404 Not Found error.
func IsNotFound(err error) bool {
	return isHTTPStatus(err, http.StatusNotFound)
}

// IsTransientComputeError identifies retryable Compute Engine API errors.
func IsTransientComputeError(err error) bool {
	var apiErr *googleapi.Error
	if !errors.As(err, &apiErr) {
		return false
	}
	return apiErr.Code == http.StatusTooManyRequests || apiErr.Code >= 500
}

func isHTTPStatus(err error, code int) bool {
	var apiErr *googleapi.Error
	return errors.As(err, &apiErr) && apiErr.Code == code
}

// sleepContext waits for duration d or until ctx is canceled.
func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// isRolloutInProgress reports whether err indicates an OSPolicyAssignment rollout is still active.
func isRolloutInProgress(err error) bool {
	return isHTTPStatus(err, http.StatusBadRequest) && strings.Contains(err.Error(), "rollout is currently in progress")
}

// waitOSPolicyCreateSlot paces concurrent OSPolicyAssignment Create calls across tests.
func (c *Client) waitOSPolicyCreateSlot(ctx context.Context) error {
	c.osPolicyCreateMu.Lock()
	slot := time.Now()
	if c.nextOSPolicyCreate.After(slot) {
		slot = c.nextOSPolicyCreate
	}
	c.nextOSPolicyCreate = slot.Add(osPolicyCreateMinInterval)
	c.osPolicyCreateMu.Unlock()

	return sleepContext(ctx, time.Until(slot))
}

// CreateOSPolicyAssignment creates an OS Config v1 OSPolicyAssignment and waits for the rollout operation to complete.
func (c *Client) CreateOSPolicyAssignment(ctx context.Context, project, zone, assignmentID string, assignment *osconfig.OSPolicyAssignment) error {
	parent := fmt.Sprintf("projects/%s/locations/%s", project, zone)

	var op *osconfig.Operation
	backoff := 10 * time.Second
	const maxBackoff = 60 * time.Second
	for {
		if err := c.waitOSPolicyCreateSlot(ctx); err != nil {
			return fmt.Errorf("failed to create os policy assignment %s in %s: %w", assignmentID, parent, err)
		}
		var createErr error
		op, createErr = c.osconfig.Projects.Locations.OsPolicyAssignments.Create(parent, assignment).OsPolicyAssignmentId(assignmentID).Context(ctx).Do()
		if createErr == nil {
			break
		}
		if !IsTransientComputeError(createErr) {
			return fmt.Errorf("failed to create os policy assignment %s in %s: %w", assignmentID, parent, createErr)
		}
		if err := sleepContext(ctx, backoff); err != nil {
			return fmt.Errorf("failed to create os policy assignment %s in %s: %w (last error: %v)", assignmentID, parent, err, createErr)
		}
		backoff = min(backoff*2, maxBackoff)
	}

	if err := c.waitOSPolicyAssignmentOperation(ctx, op.Name); err != nil {
		cancelCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = c.osconfig.Projects.Locations.OsPolicyAssignments.Operations.Cancel(op.Name, &osconfig.CancelOperationRequest{}).Context(cancelCtx).Do()
		return fmt.Errorf("failed to wait for os policy assignment %s creation: %w", assignmentID, err)
	}

	return nil
}

// DeleteOSPolicyAssignment idempotently deletes an OS Config v1 OSPolicyAssignment and waits for completion.
func (c *Client) DeleteOSPolicyAssignment(ctx context.Context, name string) error {
	op, err := c.osconfig.Projects.Locations.OsPolicyAssignments.Delete(name).Context(ctx).Do()
	if IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to delete os policy assignment %s: %w", name, err)
	}

	if err := c.waitOSPolicyAssignmentOperation(ctx, op.Name); err != nil {
		return fmt.Errorf("failed to wait for os policy assignment %s deletion: %w", name, err)
	}
	return nil
}

// StartDeleteOSPolicyAssignment idempotently initiates deletion of an OS Config v1 OSPolicyAssignment
// without waiting for the rollout LRO to finish. It retries briefly if a previous rollout is still canceling.
func (c *Client) StartDeleteOSPolicyAssignment(ctx context.Context, name string) error {
	const (
		maxAttempts = 4
		retryDelay  = 5 * time.Second
	)
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		_, err := c.osconfig.Projects.Locations.OsPolicyAssignments.Delete(name).Context(ctx).Do()
		if err == nil || IsNotFound(err) {
			return nil
		}
		if attempt < maxAttempts && (IsTransientComputeError(err) || isRolloutInProgress(err)) {
			if sleepErr := sleepContext(ctx, retryDelay); sleepErr != nil {
				return fmt.Errorf("failed to delete os policy assignment %s: %w", name, sleepErr)
			}
			continue
		}
		return fmt.Errorf("failed to delete os policy assignment %s: %w", name, err)
	}
	return nil
}

// waitOSPolicyAssignmentOperation polls an OS policy assignment long-running operation until completion.
func (c *Client) waitOSPolicyAssignmentOperation(ctx context.Context, opName string) error {
	return PollUntil(ctx, c.pollInterval, fmt.Sprintf("os policy assignment operation %s", opName), func(ctx context.Context) (string, bool, error) {
		op, err := c.osconfig.Projects.Locations.OsPolicyAssignments.Operations.Get(opName).Context(ctx).Do()
		if err != nil {
			if IsTransientComputeError(err) {
				return fmt.Sprintf("transient operation read: %v", err), false, nil
			}
			return "", false, err
		}
		if !op.Done {
			return "status=RUNNING", false, nil
		}
		if op.Error != nil {
			return "", false, fmt.Errorf("operation failed: %s (code %d)", op.Error.Message, op.Error.Code)
		}
		return "status=DONE", true, nil
	})
}

// GetOSPolicyAssignmentReport retrieves an OS policy assignment report for a given VM instance.
func (c *Client) GetOSPolicyAssignmentReport(ctx context.Context, project, zone, instance, assignmentID string) (*osconfig.OSPolicyAssignmentReport, error) {
	name := fmt.Sprintf("projects/%s/locations/%s/instances/%s/osPolicyAssignments/%s/report", project, zone, instance, assignmentID)
	report, err := c.osconfig.Projects.Locations.Instances.OsPolicyAssignments.Reports.Get(name).Context(ctx).Do()
	if err != nil {
		return nil, fmt.Errorf("failed to get os policy assignment report %s: %w", name, err)
	}
	return report, nil
}

// GetGuestAttributes retrieves guest attribute entries for an instance at queryPath.
func (c *Client) GetGuestAttributes(ctx context.Context, project, zone, instance, queryPath string) ([]*compute.GuestAttributesEntry, error) {
	resp, err := c.compute.Instances.GetGuestAttributes(project, zone, instance).QueryPath(queryPath).Context(ctx).Do()
	if err != nil {
		return nil, fmt.Errorf("failed to get guest attributes %q for instance %s: %w", queryPath, instance, err)
	}
	if resp.QueryValue != nil && len(resp.QueryValue.Items) > 0 {
		return resp.QueryValue.Items, nil
	}
	if resp.VariableValue != "" {
		return []*compute.GuestAttributesEntry{{
			Key:   resp.VariableKey,
			Value: resp.VariableValue,
		}}, nil
	}
	return nil, nil
}

// AddInstanceMetadata updates or adds metadata items on a running Compute Engine instance and waits for completion.
func (c *Client) AddInstanceMetadata(ctx context.Context, project, zone, name string, updates map[string]string) error {
	inst, err := c.compute.Instances.Get(project, zone, name).Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("get instance %s for metadata update: %w", name, err)
	}

	metadata := inst.Metadata
	if metadata == nil {
		metadata = &compute.Metadata{}
	}

	var items []*compute.MetadataItems
	for _, item := range metadata.Items {
		if item == nil {
			continue
		}
		if _, exists := updates[item.Key]; exists {
			continue
		}
		items = append(items, item)
	}
	for k, v := range updates {
		val := v
		items = append(items, &compute.MetadataItems{
			Key:   k,
			Value: &val,
		})
	}
	metadata.Items = items

	op, err := c.compute.Instances.SetMetadata(project, zone, name, metadata).Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("set metadata on instance %s: %w", name, err)
	}

	if err := c.waitZoneOperation(ctx, project, zone, op.Name); err != nil {
		return fmt.Errorf("wait for metadata update on instance %s: %w", name, err)
	}

	return nil
}
