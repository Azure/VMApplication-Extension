// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.
//
// These tests cover retry eligibility resolution, durable replay protection, and the
// three removalPolicy behaviors in actionplan.New/Execute (see
// packageregistry.RetryActionName). Reboot-phase resumption (carrying forward an
// interrupted remove/install phase) is implemented in a later step.

package actionplan

import (
	"testing"

	"github.com/Azure/VMApplication-Extension/internal/packageregistry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newVMAppIncoming(appName, version string, order *int) *packageregistry.VMAppPackageIncoming {
	return &packageregistry.VMAppPackageIncoming{
		ApplicationName: appName,
		Version:         version,
		InstallCommand:  "install " + appName + " " + version,
		RemoveCommand:   "remove " + appName + " " + version,
		UpdateCommand:   "update " + appName + " " + version,
		Order:           order,
	}
}

func findOperationResult(results *PackageOperationResults, operation string, appName string) *PackageOperationResult {
	for i := range *results {
		if (*results)[i].Operation == operation && (*results)[i].PackageName == appName {
			return &(*results)[i]
		}
	}
	return nil
}

// --- New(): eligibility and replay-protection decisions (white-box) ---

func TestNew_RetryEligible_RealAppDesired_NewTick_TracksAndSuppresses(t *testing.T) {
	existing := getVmAppPackageCurrent("app1", "1.0")
	currentReg := packageregistry.CurrentPackageRegistry{"app1": &existing}
	incoming := packageregistry.VMAppPackageIncomingCollection{newVMAppIncoming("app1", "1.0", &one)}
	request := packageregistry.RetryRequest{ApplicationName: "app1", ActionName: "retry", TickCount: 10, RemovalPolicy: packageregistry.RetryRemovalNone}

	plan := New(currentReg, incoming, environment, new(NoopHostGaCommunicator), el, []packageregistry.RetryRequest{request})

	require.Contains(t, plan.retryEligible, "app1")
	assert.Equal(t, request, plan.retryEligible["app1"])
	assert.True(t, plan.retrySuppressed["app1"])
	assert.Empty(t, plan.retrySkips)
	assert.Empty(t, plan.retryRegistryStamps)
}

func TestNew_RetryAlreadyHandled_EqualOrLowerTick_IsDroppedWithoutSuppressing(t *testing.T) {
	for _, lastHandled := range []uint64{10, 20} {
		existing := getVmAppPackageCurrent("app1", "1.0")
		existing.LastRetryTickCount = lastHandled
		currentReg := packageregistry.CurrentPackageRegistry{"app1": &existing}
		incoming := packageregistry.VMAppPackageIncomingCollection{newVMAppIncoming("app1", "1.0", &one)}
		request := packageregistry.RetryRequest{ApplicationName: "app1", ActionName: "retry", TickCount: 10, RemovalPolicy: packageregistry.RetryRemovalNone}

		plan := New(currentReg, incoming, environment, new(NoopHostGaCommunicator), el, []packageregistry.RetryRequest{request})

		assert.NotContains(t, plan.retryEligible, "app1")
		assert.False(t, plan.retrySuppressed["app1"], "an already-handled retry must not suppress normal planning")
		assert.Empty(t, plan.retrySkips)
		assert.Empty(t, plan.retryRegistryStamps)
	}
}

func TestNew_RetryMissingApplication_SkipsAndStampsPlaceholder(t *testing.T) {
	currentReg := packageregistry.CurrentPackageRegistry{}
	incoming := packageregistry.VMAppPackageIncomingCollection{newVMAppIncoming("ghost", "1.0", &one)}
	request := packageregistry.RetryRequest{ApplicationName: "ghost", ActionName: "retry", TickCount: 50, RemovalPolicy: packageregistry.RetryRemovalNone}

	plan := New(currentReg, incoming, environment, new(NoopHostGaCommunicator), el, []packageregistry.RetryRequest{request})

	assert.NotContains(t, plan.retryEligible, "ghost")
	assert.True(t, plan.retrySuppressed["ghost"])
	require.Len(t, plan.retrySkips, 1)
	assert.Equal(t, "ghost", plan.retrySkips[0].request.ApplicationName)
	assert.Contains(t, plan.retrySkips[0].reason, "not currently installed")

	require.Len(t, plan.retryRegistryStamps, 1)
	stamp := plan.retryRegistryStamps[0]
	assert.Equal(t, "ghost", stamp.ApplicationName)
	assert.True(t, stamp.RetryPlaceholder)
	assert.EqualValues(t, 50, stamp.LastRetryTickCount)
}

func TestNew_RetryApplicationBeingRemoved_SkipsWithoutStamp(t *testing.T) {
	existing := getVmAppPackageCurrent("app1", "1.0")
	currentReg := packageregistry.CurrentPackageRegistry{"app1": &existing}
	// app1 is not in the desired collection this round: it is being removed.
	incoming := packageregistry.VMAppPackageIncomingCollection{}
	request := packageregistry.RetryRequest{ApplicationName: "app1", ActionName: "retry", TickCount: 60, RemovalPolicy: packageregistry.RetryRemovalNone}

	plan := New(currentReg, incoming, environment, new(NoopHostGaCommunicator), el, []packageregistry.RetryRequest{request})

	assert.NotContains(t, plan.retryEligible, "app1")
	assert.True(t, plan.retrySuppressed["app1"])
	require.Len(t, plan.retrySkips, 1)
	assert.Contains(t, plan.retrySkips[0].reason, "being removed")
	assert.Empty(t, plan.retryRegistryStamps, "a real application's own registry entry (and watermark) is deleted by the implicit uninstall; no placeholder is needed")
}

func TestNew_RetryPlaceholderApplication_TreatedAsMissingNotReal(t *testing.T) {
	placeholder := packageregistry.VMAppPackageCurrent{ApplicationName: "ghost", RetryPlaceholder: true, LastRetryTickCount: 5}
	currentReg := packageregistry.CurrentPackageRegistry{"ghost": &placeholder}
	incoming := packageregistry.VMAppPackageIncomingCollection{newVMAppIncoming("ghost", "1.0", &one)}
	request := packageregistry.RetryRequest{ApplicationName: "ghost", ActionName: "retry", TickCount: 50, RemovalPolicy: packageregistry.RetryRemovalNone}

	plan := New(currentReg, incoming, environment, new(NoopHostGaCommunicator), el, []packageregistry.RetryRequest{request})

	assert.NotContains(t, plan.retryEligible, "ghost")
	require.Len(t, plan.retrySkips, 1)
	assert.Contains(t, plan.retrySkips[0].reason, "not currently installed")
	require.Len(t, plan.retryRegistryStamps, 1)
	assert.EqualValues(t, 50, plan.retryRegistryStamps[0].LastRetryTickCount)
}

func TestNew_MultipleIndependentApplications_EachTrackedSeparately(t *testing.T) {
	existingApp1 := getVmAppPackageCurrent("app1", "1.0")
	currentReg := packageregistry.CurrentPackageRegistry{"app1": &existingApp1}
	incoming := packageregistry.VMAppPackageIncomingCollection{
		newVMAppIncoming("app1", "1.0", &one),
		newVMAppIncoming("app2", "1.0", &one),
	}
	requests := []packageregistry.RetryRequest{
		{ApplicationName: "app1", ActionName: "retry", TickCount: 10, RemovalPolicy: packageregistry.RetryRemovalNone},
		{ApplicationName: "app2", ActionName: "retry", TickCount: 20, RemovalPolicy: packageregistry.RetryRemovalNone},
	}

	plan := New(currentReg, incoming, environment, new(NoopHostGaCommunicator), el, requests)

	assert.Contains(t, plan.retryEligible, "app1")
	assert.NotContains(t, plan.retryEligible, "app2", "app2 has no real registry entry, so it must be skipped instead of tracked as eligible")
	require.Len(t, plan.retrySkips, 1)
	assert.Equal(t, "app2", plan.retrySkips[0].request.ApplicationName)
}

// --- Execute(): persistence and reporting of retry skip decisions (black-box) ---

func TestExecute_RetryMissingApplication_EmitsSkipResultAndPersistsPlaceholder(t *testing.T) {
	initializeTest(t)
	defer cleanupTest()

	request := packageregistry.RetryRequest{ApplicationName: "ghost", ActionName: "retry", Timestamp: "ts-missing", TickCount: 50, RemovalPolicy: packageregistry.RetryRemovalNone}

	cmdHandler := NewCommandHandlerMock(mockCommandExecutorNoError)
	newReg, _, statusMessage, executeError := executeActionPlan(t,
		packageregistry.VMAppPackageCurrentCollection{},
		packageregistry.VMAppPackageIncomingCollection{},
		cmdHandler, request)

	assert.Empty(t, cmdHandler.Result, "no command should ever run for a missing application")
	assert.NoError(t, executeError.GetErrorIfDeploymentFailed())

	results, ok := statusMessage.(*PackageOperationResults)
	require.True(t, ok)
	summary := findOperationResult(results, "retry", "ghost")
	require.NotNil(t, summary)
	assert.Contains(t, summary.Result, "Skipped")
	assert.Equal(t, "ts-missing", summary.Timestamp)

	placeholder, exists := newReg["ghost"]
	require.True(t, exists, "a placeholder must durably remember that this tick has been handled")
	assert.True(t, placeholder.RetryPlaceholder)
	assert.EqualValues(t, 50, placeholder.LastRetryTickCount)
}

func TestExecute_RetryApplicationBeingRemoved_EmitsSkipAndStillRemoves(t *testing.T) {
	initializeTest(t)
	defer cleanupTest()

	existing := getVmAppPackageCurrent("app1", "1.0")
	request := packageregistry.RetryRequest{ApplicationName: "app1", ActionName: "retry", Timestamp: "ts-removing", TickCount: 60, RemovalPolicy: packageregistry.RetryRemovalNone}

	cmdHandler := NewCommandHandlerMock(mockCommandExecutorNoError)
	newReg, _, statusMessage, _ := executeActionPlan(t,
		packageregistry.VMAppPackageCurrentCollection{&existing},
		packageregistry.VMAppPackageIncomingCollection{},
		cmdHandler, request)

	require.Len(t, cmdHandler.Result, 1, "the implicit uninstall should still run")
	assert.Equal(t, existing.RemoveCommand, cmdHandler.Result[0].command)

	results, ok := statusMessage.(*PackageOperationResults)
	require.True(t, ok)
	summary := findOperationResult(results, "retry", "app1")
	require.NotNil(t, summary)
	assert.Contains(t, summary.Result, "Skipped")
	assert.Contains(t, summary.Result, "being removed")

	_, exists := newReg["app1"]
	assert.False(t, exists, "the application should be fully removed, not left behind as a placeholder")
}

func TestExecute_RetryEligible_ReplacesNormalOperation_WithItsOwnCommandOnly(t *testing.T) {
	initializeTest(t)
	defer cleanupTest()

	existing := getVmAppPackageCurrent("app1", "1.0")
	// A version change would normally trigger a remove+install (no update command);
	// the retry (none policy) must replace that with install only, using the desired
	// package, not the normal remove+install pair.
	incoming := newVMAppIncoming("app1", "2.0", &one)
	request := packageregistry.RetryRequest{ApplicationName: "app1", ActionName: "retry", TickCount: 10, RemovalPolicy: packageregistry.RetryRemovalNone}

	cmdHandler := NewCommandHandlerMock(mockCommandExecutorNoError)
	newReg, plan, _, executeError := executeActionPlan(t,
		packageregistry.VMAppPackageCurrentCollection{&existing},
		packageregistry.VMAppPackageIncomingCollection{incoming},
		cmdHandler, request)

	require.Len(t, cmdHandler.Result, 1, "only the retry's own install command must run, not the normal remove+install pair")
	assert.Equal(t, incoming.InstallCommand, cmdHandler.Result[0].command)
	assert.NoError(t, executeError.GetErrorIfDeploymentFailed())
	assert.Contains(t, plan.retryEligible, "app1")
	assert.Equal(t, "2.0", newReg["app1"].Version)
}

func TestExecute_PlaceholderWithoutNewRequest_IsNotRemovedOrTreatedAsInstalled(t *testing.T) {
	initializeTest(t)
	defer cleanupTest()

	placeholder := packageregistry.VMAppPackageCurrent{ApplicationName: "ghost", RetryPlaceholder: true, LastRetryTickCount: 5}

	cmdHandler := NewCommandHandlerMock(mockCommandExecutorNoError)
	newReg, _, _, _ := executeActionPlan(t,
		packageregistry.VMAppPackageCurrentCollection{&placeholder},
		packageregistry.VMAppPackageIncomingCollection{},
		cmdHandler)

	assert.Empty(t, cmdHandler.Result, "a placeholder is not an installed application and must not trigger a remove command")
	entry, exists := newReg["ghost"]
	require.True(t, exists, "a placeholder must persist even when it is not part of this run's retry requests")
	assert.True(t, entry.RetryPlaceholder)
}

func TestExecute_PlaceholderApplication_FreshInstallProceedsNormally(t *testing.T) {
	initializeTest(t)
	defer cleanupTest()

	placeholder := packageregistry.VMAppPackageCurrent{ApplicationName: "app1", RetryPlaceholder: true, LastRetryTickCount: 5}
	incoming := newVMAppIncoming("app1", "1.0", &one)

	cmdHandler := NewCommandHandlerMock(mockCommandExecutorNoError)
	newReg, _, _, executeError := executeActionPlan(t,
		packageregistry.VMAppPackageCurrentCollection{&placeholder},
		packageregistry.VMAppPackageIncomingCollection{incoming},
		cmdHandler)

	require.Len(t, cmdHandler.Result, 1, "a placeholder must not block a fresh install for the same application name")
	assert.Equal(t, incoming.InstallCommand, cmdHandler.Result[0].command)
	assert.NoError(t, executeError.GetErrorIfDeploymentFailed())
	assert.False(t, newReg["app1"].RetryPlaceholder, "the placeholder must be replaced by a real installed entry")
}

// --- The three removalPolicy behaviors ---

// none: only the install command runs, and the synthesized "retry" summary uses
// whatever reserved action name was actually accepted (not a hardcoded "retry"), so
// changing packageregistry.RetryActionName does not require any other change.
func TestRetry_NonePolicy_RunsInstallOnly_UsesAcceptedActionName(t *testing.T) {
	initializeTest(t)
	defer cleanupTest()

	existing := getVmAppPackageCurrent("app1", "1.0")
	incoming := newVMAppIncoming("app1", "1.0", &one)
	request := packageregistry.RetryRequest{
		ApplicationName: "app1",
		ActionName:      "reinstall", // simulates an alternate RetryActionName value
		Timestamp:       "ts-none",
		TickCount:       10,
		RemovalPolicy:   packageregistry.RetryRemovalNone,
	}

	cmdHandler := NewCommandHandlerMock(mockCommandExecutorNoError)
	newReg, _, statusMessage, executeError := executeActionPlan(t,
		packageregistry.VMAppPackageCurrentCollection{&existing},
		packageregistry.VMAppPackageIncomingCollection{incoming},
		cmdHandler, request)

	require.Len(t, cmdHandler.Result, 1, "only the install command should run")
	assert.Equal(t, incoming.InstallCommand, cmdHandler.Result[0].command)
	assert.NoError(t, executeError.GetErrorIfDeploymentFailed())

	results, ok := statusMessage.(*PackageOperationResults)
	require.True(t, ok)
	summary := findOperationResult(results, "reinstall", "app1")
	require.NotNil(t, summary, "a retry summary result should be reported using the accepted action name")
	assert.Equal(t, Success, summary.Result)
	assert.Equal(t, "1.0", summary.AppVersion)
	assert.Equal(t, "ts-none", summary.Timestamp)

	assert.EqualValues(t, 10, newReg["app1"].LastRetryTickCount)
	assert.Equal(t, packageregistry.NoAction, newReg["app1"].OngoingOperation)
}

// bestEffort: a failed remove must not prevent install from running, and must not be
// attributed to deployment failure even when TreatFailureAsDeploymentFailure is true.
func TestRetry_BestEffort_RemoveFails_InstallStillRunsAndSucceeds(t *testing.T) {
	initializeTest(t)
	defer cleanupTest()

	existing := getVmAppPackageCurrent("app1", "1.0")
	existing.RemoveCommand = "fail-remove app1 1.0"
	incoming := newVMAppIncoming("app1", "1.0", &one)
	request := packageregistry.RetryRequest{
		ApplicationName:                 "app1",
		ActionName:                      "retry",
		Timestamp:                       "ts-be",
		TickCount:                       20,
		RemovalPolicy:                   packageregistry.RetryRemovalBestEffort,
		TreatFailureAsDeploymentFailure: true,
	}

	cmdHandler := NewCommandHandlerMock(mockCommandFailOnDemand)
	newReg, _, statusMessage, executeError := executeActionPlan(t,
		packageregistry.VMAppPackageCurrentCollection{&existing},
		packageregistry.VMAppPackageIncomingCollection{incoming},
		cmdHandler, request)

	require.Len(t, cmdHandler.Result, 2, "both remove and install should run")
	assert.Equal(t, existing.RemoveCommand, cmdHandler.Result[0].command)
	assert.Equal(t, incoming.InstallCommand, cmdHandler.Result[1].command)
	assert.NoError(t, executeError.GetErrorIfDeploymentFailed(), "a bestEffort remove failure must not fail deployment")

	results, ok := statusMessage.(*PackageOperationResults)
	require.True(t, ok)
	summary := findOperationResult(results, "retry", "app1")
	require.NotNil(t, summary)
	assert.Contains(t, summary.Result, Success)
	assert.Contains(t, summary.Result, "remove failed")

	assert.EqualValues(t, 20, newReg["app1"].LastRetryTickCount)
}

// required: a failed remove must skip install and, when TreatFailureAsDeploymentFailure
// is true, be attributed to deployment failure even though install (the only action
// normally attributed) never ran.
func TestRetry_Required_RemoveFails_InstallSkipped_DeploymentFailureWhenFlagTrue(t *testing.T) {
	initializeTest(t)
	defer cleanupTest()

	existing := getVmAppPackageCurrent("app1", "1.0")
	existing.RemoveCommand = "fail-remove app1 1.0"
	incoming := newVMAppIncoming("app1", "1.0", &one)
	request := packageregistry.RetryRequest{
		ApplicationName:                 "app1",
		ActionName:                      "retry",
		Timestamp:                       "ts-req-fail",
		TickCount:                       30,
		RemovalPolicy:                   packageregistry.RetryRemovalRequired,
		TreatFailureAsDeploymentFailure: true,
	}

	cmdHandler := NewCommandHandlerMock(mockCommandFailOnDemand)
	newReg, _, statusMessage, executeError := executeActionPlan(t,
		packageregistry.VMAppPackageCurrentCollection{&existing},
		packageregistry.VMAppPackageIncomingCollection{incoming},
		cmdHandler, request)

	require.Len(t, cmdHandler.Result, 1, "install must be skipped after a required removal fails")
	assert.Equal(t, existing.RemoveCommand, cmdHandler.Result[0].command)
	assert.Error(t, executeError.GetErrorIfDeploymentFailed(), "a required-policy removal failure must be attributed to deployment failure")

	results, ok := statusMessage.(*PackageOperationResults)
	require.True(t, ok)
	summary := findOperationResult(results, "retry", "app1")
	require.NotNil(t, summary)
	assert.Contains(t, summary.Result, Failed)
	assert.Contains(t, summary.Result, "install skipped")

	assert.EqualValues(t, 30, newReg["app1"].LastRetryTickCount, "a terminally failed retry must still be consumed")
}

func TestRetry_Required_RemoveFails_NoDeploymentFailureWhenFlagFalse(t *testing.T) {
	initializeTest(t)
	defer cleanupTest()

	existing := getVmAppPackageCurrent("app1", "1.0")
	existing.RemoveCommand = "fail-remove app1 1.0"
	incoming := newVMAppIncoming("app1", "1.0", &one)
	request := packageregistry.RetryRequest{
		ApplicationName:                 "app1",
		ActionName:                      "retry",
		Timestamp:                       "ts-req-fail-noflag",
		TickCount:                       31,
		RemovalPolicy:                   packageregistry.RetryRemovalRequired,
		TreatFailureAsDeploymentFailure: false,
	}

	cmdHandler := NewCommandHandlerMock(mockCommandFailOnDemand)
	_, _, statusMessage, executeError := executeActionPlan(t,
		packageregistry.VMAppPackageCurrentCollection{&existing},
		packageregistry.VMAppPackageIncomingCollection{incoming},
		cmdHandler, request)

	assert.NoError(t, executeError.GetErrorIfDeploymentFailed())
	results, ok := statusMessage.(*PackageOperationResults)
	require.True(t, ok)
	summary := findOperationResult(results, "retry", "app1")
	require.NotNil(t, summary, "the failure must still be visible in operation results even though it isn't a deployment failure")
	assert.Contains(t, summary.Result, Failed)
}

func TestRetry_Required_RemoveSucceeds_InstallRunsAndSucceeds(t *testing.T) {
	initializeTest(t)
	defer cleanupTest()

	existing := getVmAppPackageCurrent("app1", "1.0")
	incoming := newVMAppIncoming("app1", "2.0", &one) // also exercises retry overriding what would otherwise be an update
	request := packageregistry.RetryRequest{
		ApplicationName: "app1",
		ActionName:      "retry",
		Timestamp:       "ts-req-ok",
		TickCount:       40,
		RemovalPolicy:   packageregistry.RetryRemovalRequired,
	}

	cmdHandler := NewCommandHandlerMock(mockCommandExecutorNoError)
	newReg, _, statusMessage, executeError := executeActionPlan(t,
		packageregistry.VMAppPackageCurrentCollection{&existing},
		packageregistry.VMAppPackageIncomingCollection{incoming},
		cmdHandler, request)

	require.Len(t, cmdHandler.Result, 2)
	assert.Equal(t, existing.RemoveCommand, cmdHandler.Result[0].command)
	assert.Equal(t, incoming.InstallCommand, cmdHandler.Result[1].command)
	assert.NoError(t, executeError.GetErrorIfDeploymentFailed())

	results, ok := statusMessage.(*PackageOperationResults)
	require.True(t, ok)
	summary := findOperationResult(results, "retry", "app1")
	require.NotNil(t, summary)
	assert.Equal(t, Success, summary.Result)
	assert.Equal(t, "2.0", summary.AppVersion)
	assert.Equal(t, "2.0", newReg["app1"].Version)
	assert.EqualValues(t, 40, newReg["app1"].LastRetryTickCount)
}

// Retry must respect application order: if a lower-order application's normal
// operation fails, a higher-order application's retry must neither be attempted nor
// consumed (so it can still run on a later enable once the lower-order issue clears).
func TestRetry_BlockedByLowerOrderFailure_IsNotAttemptedOrConsumed(t *testing.T) {
	initializeTest(t)
	defer cleanupTest()

	failingIncoming := newVMAppIncoming("app1", "1.0", &one)
	failingIncoming.InstallCommand = "fail-install app1"

	orderTwo := 2
	existingApp2 := getVmAppPackageCurrent("app2", "1.0")
	incomingApp2 := newVMAppIncoming("app2", "1.0", &orderTwo)
	request := packageregistry.RetryRequest{
		ApplicationName: "app2",
		ActionName:      "retry",
		Timestamp:       "ts-blocked",
		TickCount:       80,
		RemovalPolicy:   packageregistry.RetryRemovalRequired,
	}

	cmdHandler := NewCommandHandlerMock(mockCommandFailOnDemand)
	newReg, _, statusMessage, _ := executeActionPlan(t,
		packageregistry.VMAppPackageCurrentCollection{&existingApp2},
		packageregistry.VMAppPackageIncomingCollection{failingIncoming, incomingApp2},
		cmdHandler, request)

	for _, result := range cmdHandler.Result {
		assert.NotContains(t, result.command, "app2", "app2's retry commands must not run once app1 (lower order) fails")
	}

	results, ok := statusMessage.(*PackageOperationResults)
	require.True(t, ok)
	assert.Nil(t, findOperationResult(results, "retry", "app2"),
		"a retry blocked by order must not be summarized as terminal")
	assert.EqualValues(t, 0, newReg["app2"].LastRetryTickCount, "a blocked retry must be reconsidered on the next enable")
}

// A retry tick that has already produced a terminal outcome in a previous run must
// not run again on a later enable, even when the same request is resubmitted.
func TestRetry_ReplayProtection_AlreadyHandledTickIsNotReexecuted(t *testing.T) {
	initializeTest(t)
	defer cleanupTest()

	existing := getVmAppPackageCurrent("app1", "1.0")
	incoming := newVMAppIncoming("app1", "1.0", &one)
	request := packageregistry.RetryRequest{
		ApplicationName: "app1",
		ActionName:      "retry",
		Timestamp:       "ts-replay",
		TickCount:       70,
		RemovalPolicy:   packageregistry.RetryRemovalNone,
	}

	cmdHandler1 := NewCommandHandlerMock(mockCommandExecutorNoError)
	newReg, _, _, _ := executeActionPlan(t,
		packageregistry.VMAppPackageCurrentCollection{&existing},
		packageregistry.VMAppPackageIncomingCollection{incoming},
		cmdHandler1, request)
	require.Len(t, cmdHandler1.Result, 1)
	require.EqualValues(t, 70, newReg["app1"].LastRetryTickCount)

	cmdHandler2 := NewCommandHandlerMock(mockCommandExecutorNoError)
	_, _, statusMessage2, _ := executeActionPlan(t,
		newReg.GetPackageCollection(),
		packageregistry.VMAppPackageIncomingCollection{incoming},
		cmdHandler2, request)
	assert.Empty(t, cmdHandler2.Result, "an already-handled retry tick must not run the install command again")
	results2, ok := statusMessage2.(*PackageOperationResults)
	require.True(t, ok)
	assert.Nil(t, findOperationResult(results2, "retry", "app1"))
}
