// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package actionplan

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/Azure/VMApplication-Extension/internal/hostgacommunicator"
	"github.com/Azure/VMApplication-Extension/internal/packageregistry"
	"github.com/Azure/VMApplication-Extension/pkg/utils"
	"github.com/Azure/azure-extension-platform/pkg/commandhandler"
	"github.com/Azure/azure-extension-platform/pkg/constants"
	"github.com/Azure/azure-extension-platform/pkg/extensionerrors"
	"github.com/Azure/azure-extension-platform/pkg/extensionevents"
	"github.com/Azure/azure-extension-platform/pkg/handlerenv"
	"github.com/Azure/azure-extension-platform/pkg/logging"
)

type action struct {
	// vmAppPackage is not a pointer type on purpose, we don't want it to be mutated
	vmAppPackage                    packageregistry.VMAppPackageCurrent
	treatFailureAsDeploymentFailure bool
	actionToPerform                 packageregistry.ActionEnum
	// attributeRemoveFailureToDeployment is only meaningful for actionToPerform ==
	// packageregistry.RetryRemove. It is set when a retry's removalPolicy is
	// "required", so that a failed removal (which causes the paired install to be
	// skipped) is still attributed to deployment failure the way an Install/Update
	// failure would be, since install itself never runs in that case.
	attributeRemoveFailureToDeployment bool
}

const Success = "SUCCESS"
const Failed = "FAILED"

// when an update requires an implicit remove and uninstall, the install is dependent on the remove
// this data structure helps us skip the install if the remove fails
type dependentActions []*action

type ActionPlan struct {
	environment         *handlerenv.HandlerEnvironment
	unorderedOperations []dependentActions
	// we need to skip the actions that have a higher order number if applications in the lower order numbers fail
	// this data structure helps us achieve it
	orderedOperations map[int][]dependentActions
	// we keep the user provided orders sorted order to look up the orderedOperations map
	// remember to sort while initializing
	sortedOrder                 []int
	unorderedImplicitUninstalls []*action
	hostGaCommunicator          hostgacommunicator.IHostGaCommunicator
	logger                      *logging.ExtensionLogger

	// retry-related bookkeeping; all are empty when no retry requests were passed to New.
	//
	// retryEligible tracks, per application, a retry request whose application is
	// currently installed (a real, non-placeholder registry entry) and still part of
	// the desired configuration, and whose tick count has not already been handled.
	// buildRetryOperations turns each of these into the actual remove/install
	// action(s) for its removalPolicy; retryTracking records their outcome. Reboot-
	// phase resumption (carrying forward an interrupted phase) is not yet implemented.
	retryEligible map[string]packageregistry.RetryRequest
	// retrySuppressed marks applications whose normal install/update/no-op planning
	// must not run this round because a retry request (eligible or skipped) applies to
	// them instead.
	retrySuppressed map[string]bool
	// retrySkips records retry requests that could not be applied because their
	// application is not currently installed, or is being removed from the VM
	// application profile this round.
	retrySkips []retrySkip
	// retryRegistryStamps are placeholder/updated registry entries that must be
	// persisted (even if nothing else touches the registry this round) purely to
	// durably record that a retry tick count has been handled.
	retryRegistryStamps []*packageregistry.VMAppPackageCurrent
	// retryTrackingOrder preserves a deterministic iteration order over
	// retryTrackingByApp (map iteration order is not deterministic in Go), so that
	// synthesized retry summary results are reported in a stable order.
	retryTrackingOrder []string
	// retryTrackingByApp holds one entry per eligible retry request, populated by
	// buildRetryOperations.
	retryTrackingByApp map[string]*retryTracking
	// retryActionTracking maps a built remove/install action back to its retryTracking
	// entry, so Execute can record each action's outcome without changing the
	// structure of its existing execution loops.
	retryActionTracking map[*action]*retryTracking
}

// retrySkip records a retry request that could not be applied because its application
// is not currently installed (or is being removed from the VM application profile).
type retrySkip struct {
	request packageregistry.RetryRequest
	reason  string
}

// retryTracking tracks the planned remove/install action(s) (if any) for one
// application's retry request, so Execute can record their outcomes and
// synthesize a single summarized "retry" operation result once the request reaches
// a terminal outcome.
type retryTracking struct {
	request       packageregistry.RetryRequest
	targetVersion string

	removeAction    *action
	removeAttempted bool
	removeErr       error

	installAction    *action
	installAttempted bool
	installErr       error
}

// terminal reports whether this retry request has reached a final outcome this run,
// as opposed to being interrupted by a reboot (in which case the process exits before
// reaching the code that checks this, so the request is deliberately left
// non-terminal: its application registry entry already retains the in-progress
// operation and reboot count via the normal reboot-handling path in executeHelper).
func (rt *retryTracking) terminal() bool {
	if rt.installAttempted {
		return true
	}
	// required policy: a failed remove is terminal because install is deliberately
	// skipped.
	return rt.removeAttempted && rt.removeErr != nil && rt.request.RemovalPolicy == packageregistry.RetryRemovalRequired
}

// outcomeResult produces the human-readable result string for the synthesized "retry"
// operation summary. It must only be called once terminal() is true.
func (rt *retryTracking) outcomeResult() string {
	if rt.installAttempted {
		if rt.installErr == nil {
			if rt.removeAttempted && rt.removeErr != nil {
				return fmt.Sprintf("%s (remove failed: %v, install succeeded)", Success, rt.removeErr)
			}
			return Success
		}
		if rt.removeAttempted && rt.removeErr != nil {
			return fmt.Sprintf("%s remove failed: %v; install failed: %v", Failed, rt.removeErr, rt.installErr)
		}
		return fmt.Sprintf("%s install failed: %v", Failed, rt.installErr)
	}
	return fmt.Sprintf("%s remove failed: %v, install skipped", Failed, rt.removeErr)
}

type IResult interface {
	ToJsonString() string
}

type StatusErrorMessage string

func (err StatusErrorMessage) ToJsonString() string {
	return string(err)
}

type PackageOperationResults []PackageOperationResult

func (packageOperationResults *PackageOperationResults) ToJsonString() (message string) {
	jsonBytes, err := json.Marshal(packageOperationResults)
	if err != nil {
		message = fmt.Sprintf("%v", packageOperationResults)
	} else {
		message = string(jsonBytes)
	}
	return
}

type PackageOperationResult struct {
	PackageName                     string `json:"package"`
	AppVersion                      string `json:"version"`
	Operation                       string `json:"operation"`
	Result                          string `json:"result"`
	TreatFailureAsDeploymentFailure bool   `json:"treatFailureAsDeploymentFailure"`
	Timestamp                       string `json:"timestamp"`
}

func appendExecutionResult(executionResult *PackageOperationResults, act *action, err error) {
	if err == nil {
		*executionResult = append(*executionResult, PackageOperationResult{PackageName: act.vmAppPackage.ApplicationName, AppVersion: act.vmAppPackage.Version, Operation: act.actionToPerform.ToString(), Result: Success, TreatFailureAsDeploymentFailure: act.treatFailureAsDeploymentFailure})
	} else {
		*executionResult = append(*executionResult, PackageOperationResult{PackageName: act.vmAppPackage.ApplicationName, AppVersion: act.vmAppPackage.Version, Operation: act.actionToPerform.ToString(), Result: err.Error(), TreatFailureAsDeploymentFailure: act.treatFailureAsDeploymentFailure})
	}
}

func appendExecutionResultExplicit(executionResult *PackageOperationResults, act *action, result string) {
	*executionResult = append(*executionResult, PackageOperationResult{PackageName: act.vmAppPackage.ApplicationName, AppVersion: act.vmAppPackage.Version, Operation: act.actionToPerform.ToString(), Result: result, TreatFailureAsDeploymentFailure: act.treatFailureAsDeploymentFailure})
}

type failedDeploymentError struct {
	appsWithTreatFailureAsDeploymentFailure []string
	additionalErrorForContext               error
}

func (err *failedDeploymentError) Error() string {
	stringBuilder := strings.Builder{}
	stringBuilder.WriteString("Install/Update failed for VMApps with 'TreatFailureAsDeploymentFailure' set to true:" + constants.NewLineCharacter)
	stringBuilder.WriteString(strings.Join(err.appsWithTreatFailureAsDeploymentFailure, constants.NewLineCharacter))
	stringBuilder.WriteString(constants.NewLineCharacter)
	if err.additionalErrorForContext != nil {
		// TODO: limit the length of all the errors
		stringBuilder.WriteString(fmt.Sprintf("Additional errors: %s%s", err.additionalErrorForContext.Error(), constants.NewLineCharacter))
	}
	return stringBuilder.String()
}

func updateFailDeploymentError(failDeploymentError *failedDeploymentError, act *action, singleExecutionError error) *failedDeploymentError {
	installOrUpdateFailure := act.treatFailureAsDeploymentFailure && (act.actionToPerform == packageregistry.Install || act.actionToPerform == packageregistry.Update)
	// A required-removalPolicy retry whose remove command fails skips its paired
	// install, so it must be attributed here explicitly rather than via the
	// (never-run) install action. attributeRemoveFailureToDeployment is only ever set
	// for that case, so a bestEffort remove failure is never attributed this way.
	requiredRetryRemoveFailure := act.attributeRemoveFailureToDeployment && act.actionToPerform == packageregistry.RetryRemove
	if singleExecutionError != nil && (installOrUpdateFailure || requiredRetryRemoveFailure) {
		if failDeploymentError == nil {
			failDeploymentError = &failedDeploymentError{appsWithTreatFailureAsDeploymentFailure: []string{}}
		}
		failDeploymentError.appsWithTreatFailureAsDeploymentFailure = append(failDeploymentError.appsWithTreatFailureAsDeploymentFailure, act.vmAppPackage.ApplicationName)
	}
	return failDeploymentError
}

type ExecuteError struct {
	failedDeploymentErr   *failedDeploymentError
	combinedExecuteErrors error
}

func (executeError *ExecuteError) GetCombinedExecuteError() error {
	return executeError.combinedExecuteErrors
}

func (executeError *ExecuteError) SetFailedDeploymentErr(err *failedDeploymentError) {
	executeError.failedDeploymentErr = err
}

func (executeError *ExecuteError) SetCombinedExecuteErrors(errs error) {
	executeError.combinedExecuteErrors = errs
}

func (exeucuteError *ExecuteError) update(act *action, singleExecutionError error) {
	exeucuteError.failedDeploymentErr = updateFailDeploymentError(exeucuteError.failedDeploymentErr, act, singleExecutionError)
	exeucuteError.combinedExecuteErrors = extensionerrors.CombineErrors(exeucuteError.combinedExecuteErrors, singleExecutionError)
}

func (exeucuteError *ExecuteError) GetErrorIfDeploymentFailed() error {
	if exeucuteError.failedDeploymentErr == nil {
		return nil
	}
	exeucuteError.failedDeploymentErr.additionalErrorForContext = exeucuteError.combinedExecuteErrors
	return exeucuteError.failedDeploymentErr
}

func New(currentPackageRegistry packageregistry.CurrentPackageRegistry, desiredVMAppCollection packageregistry.VMAppPackageIncomingCollection, environment *handlerenv.HandlerEnvironment, hostGaCommunicator hostgacommunicator.IHostGaCommunicator, logger *logging.ExtensionLogger, retryRequests []packageregistry.RetryRequest) *ActionPlan {

	actionPlan := &ActionPlan{
		environment:                 environment,
		unorderedOperations:         make([]dependentActions, 0),
		orderedOperations:           make(map[int][]dependentActions),
		sortedOrder:                 make([]int, 0),
		unorderedImplicitUninstalls: make([]*action, 0),
		hostGaCommunicator:          hostGaCommunicator,
		logger:                      logger,
		retryEligible:               make(map[string]packageregistry.RetryRequest),
		retrySuppressed:             make(map[string]bool),
		retryTrackingByApp:          make(map[string]*retryTracking),
		retryActionTracking:         make(map[*action]*retryTracking),
	}

	// get list of previously existing applications that don't exist in the new configuration
	packageRegistryIncoming := make(packageregistry.DesiredPackageRegistry)
	packageRegistryIncoming.Populate(desiredVMAppCollection)

	// Resolve retry requests against the current registry and the desired
	// configuration before any normal planning happens, since retry replaces an
	// application's normal operation and must suppress it this round:
	//   - a request whose tick count has already been handled is dropped silently,
	//     exactly like an already-run ordinary custom action;
	//   - a request targeting an application that is not currently installed (no real,
	//     non-placeholder registry entry) or that is being removed from the desired
	//     configuration this round is recorded as a skip, and its tick count is
	//     durably persisted so it is not reconsidered once the application appears;
	//   - otherwise the request is eligible; normal planning for that application is
	//     suppressed in its favor.
	for _, request := range retryRequests {
		vmAppCurrent, exists := currentPackageRegistry[request.ApplicationName]
		isRealApp := exists && !vmAppCurrent.RetryPlaceholder
		var lastHandledTick uint64
		if exists {
			lastHandledTick = vmAppCurrent.LastRetryTickCount
		}
		if request.TickCount <= lastHandledTick {
			continue
		}

		_, isDesired := packageRegistryIncoming[request.ApplicationName]
		if !isRealApp || !isDesired {
			reason := "application is not currently installed and cannot be retried"
			if isRealApp && !isDesired {
				reason = "application is being removed from the VM application profile and cannot be retried"
			}
			logger.Info("Retry requested for application %v but %v. Skipping and marking tick count %v as handled.",
				request.ApplicationName, reason, request.TickCount)
			actionPlan.retrySkips = append(actionPlan.retrySkips, retrySkip{request: request, reason: reason})
			actionPlan.retrySuppressed[request.ApplicationName] = true
			if !isRealApp {
				// A real application being removed needs no placeholder: its registry
				// entry (and this watermark) is deleted by the implicit uninstall
				// below, and a future retry against a re-added application is treated
				// as a fresh missing-application request.
				actionPlan.retryRegistryStamps = append(actionPlan.retryRegistryStamps, &packageregistry.VMAppPackageCurrent{
					ApplicationName:    request.ApplicationName,
					LastRetryTickCount: request.TickCount,
					RetryPlaceholder:   true,
				})
			}
			continue
		}

		actionPlan.retryEligible[request.ApplicationName] = request
		actionPlan.retrySuppressed[request.ApplicationName] = true
	}

	vmAppCurrentCollection := currentPackageRegistry.GetPackageCollection()
	for _, vmAppCurrent := range vmAppCurrentCollection {
		if vmAppCurrent.RetryPlaceholder {
			// A placeholder only remembers a consumed retry tick count for an
			// application that was never actually installed; there is nothing to
			// remove and it is not itself an installed application.
			continue
		}
		_, existsInNewConfiguration := packageRegistryIncoming[vmAppCurrent.ApplicationName]
		if !existsInNewConfiguration {
			if vmAppCurrent.OngoingOperation == packageregistry.Skipped {
				// remove the package without from the registry without calling the remove command
				logger.Info("Application %v not in incoming package collection. Cleaning up data for previously skipped installation.", vmAppCurrent.ApplicationName)
				deleteAction := &action{vmAppPackage: *vmAppCurrent, actionToPerform: packageregistry.Cleanup}
				actionPlan.unorderedImplicitUninstalls = append(actionPlan.unorderedImplicitUninstalls, deleteAction)
			} else {
				logger.Info("Application %v not in incoming package collection. Marking to delete.", vmAppCurrent.ApplicationName)
				deleteAction := &action{vmAppPackage: *vmAppCurrent, actionToPerform: packageregistry.Remove}
				actionPlan.unorderedImplicitUninstalls = append(actionPlan.unorderedImplicitUninstalls, deleteAction)
			}
		}
	}

	// second pass for updates and installs
	for _, vmAppIncoming := range desiredVMAppCollection {
		if request, hasRetry := actionPlan.retryEligible[vmAppIncoming.ApplicationName]; hasRetry {
			// This application's normal operation is replaced by its retry request.
			// currentPackageRegistry[vmAppIncoming.ApplicationName] is guaranteed to be
			// a real, non-placeholder entry here: that was already required for the
			// request to have been classified as eligible above.
			vmAppCurrent := currentPackageRegistry[vmAppIncoming.ApplicationName]
			actionPlan.buildRetryOperations(request, vmAppCurrent, vmAppIncoming)
			continue
		}
		if actionPlan.retrySuppressed[vmAppIncoming.ApplicationName] {
			// A retry request targeting this (missing, or otherwise ineligible)
			// application was skipped above: no normal operation, including what
			// would otherwise be a first install, runs for it this round.
			continue
		}

		vmAppCurrent, exists := currentPackageRegistry[vmAppIncoming.ApplicationName]
		if exists && vmAppCurrent.RetryPlaceholder {
			// A placeholder is not an installed application; treat this exactly like
			// a fresh install.
			exists = false
		}
		if exists {
			// updates
			versionsEqual := utils.AreVersionsEqual(&vmAppCurrent.Version, &vmAppIncoming.Version)
			if !versionsEqual {
				if len(vmAppIncoming.UpdateCommand) == 0 {
					// not the same version and there is no update command
					logger.Info("Application %v has version %v, but %v is desired. No update command exists, so removing and adding",
						vmAppCurrent.ApplicationName, vmAppCurrent.Version, vmAppIncoming.Version)
					deleteAction := &action{vmAppPackage: *vmAppCurrent, actionToPerform: packageregistry.RemoveForUpdate} // delete current and install incoming
					installAction := &action{vmAppPackage: *packageregistry.VMAppPackageIncomingToVmAppPackageCurrent(vmAppIncoming), treatFailureAsDeploymentFailure: vmAppIncoming.TreatFailureAsDeploymentFailure, actionToPerform: packageregistry.Install}
					actionPlan.insertOperation(vmAppIncoming.Order, deleteAction, installAction)
				} else {
					logger.Info("Application %v has version %v, but %v is desired. Will call update.",
						vmAppCurrent.ApplicationName, vmAppCurrent.Version, vmAppIncoming.Version)
					updateAction := &action{vmAppPackage: *packageregistry.VMAppPackageIncomingToVmAppPackageCurrent(vmAppIncoming), treatFailureAsDeploymentFailure: vmAppIncoming.TreatFailureAsDeploymentFailure, actionToPerform: packageregistry.Update}
					actionPlan.insertOperation(vmAppIncoming.Order, updateAction)
				}
			} else if vmAppCurrent.NumRebootsOccurred > 0 {
				logger.Info("Application %v with version %v already exists on system, but previous %v operation resulted in a reboot. Retrying operation because reboot behavior is set to 'Retry'",
					vmAppCurrent.ApplicationName, vmAppCurrent.Version, vmAppCurrent.OngoingOperation.ToString())
				// Pass in vmAppCurrent instead of vmAppIncoming since exact version already exists in registry and contains the number of reboots occurred so far
				actionAfterReboot := &action{vmAppPackage: *vmAppCurrent, treatFailureAsDeploymentFailure: vmAppIncoming.TreatFailureAsDeploymentFailure, actionToPerform: vmAppCurrent.OngoingOperation}
				actionPlan.insertOperation(vmAppIncoming.Order, actionAfterReboot)
			}
		} else {
			// installs
			logger.Info("Application %v does not exist on the system. Installing", vmAppIncoming.ApplicationName)
			installAction := &action{vmAppPackage: *packageregistry.VMAppPackageIncomingToVmAppPackageCurrent(vmAppIncoming), treatFailureAsDeploymentFailure: vmAppIncoming.TreatFailureAsDeploymentFailure, actionToPerform: packageregistry.Install}
			actionPlan.insertOperation(vmAppIncoming.Order, installAction)
		}
	}

	sort.Ints(actionPlan.sortedOrder)

	return actionPlan
}

// buildRetryOperations plans the remove/install action(s) for one application's
// eligible retry request, inserted at the application's configured order so that the
// normal ordering/failure-propagation rules in Execute apply identically to ordinary
// lifecycle operations. Remove uses the currently registered package; install uses
// the resolved desired package, even if an update command exists or the desired
// version differs from what is currently installed.
func (actionPlan *ActionPlan) buildRetryOperations(request packageregistry.RetryRequest, vmAppCurrent *packageregistry.VMAppPackageCurrent, vmAppIncoming *packageregistry.VMAppPackageIncoming) {
	rt := &retryTracking{request: request}
	actionPlan.retryTrackingByApp[request.ApplicationName] = rt
	actionPlan.retryTrackingOrder = append(actionPlan.retryTrackingOrder, request.ApplicationName)

	installPackage := packageregistry.VMAppPackageIncomingToVmAppPackageCurrent(vmAppIncoming)
	rt.targetVersion = installPackage.Version
	installAction := &action{
		vmAppPackage:                    *installPackage,
		treatFailureAsDeploymentFailure: request.TreatFailureAsDeploymentFailure,
		actionToPerform:                 packageregistry.RetryInstall,
	}
	rt.installAction = installAction
	actionPlan.retryActionTracking[installAction] = rt

	if request.RemovalPolicy == packageregistry.RetryRemovalNone {
		actionPlan.insertOperation(vmAppIncoming.Order, installAction)
		return
	}

	removeAction := &action{
		vmAppPackage:    *vmAppCurrent,
		actionToPerform: packageregistry.RetryRemove,
	}
	if request.RemovalPolicy == packageregistry.RetryRemovalRequired {
		removeAction.attributeRemoveFailureToDeployment = request.TreatFailureAsDeploymentFailure
	}
	rt.removeAction = removeAction
	actionPlan.retryActionTracking[removeAction] = rt

	if request.RemovalPolicy == packageregistry.RetryRemovalRequired {
		// dependent group: install only runs if remove succeeds.
		actionPlan.insertOperation(vmAppIncoming.Order, removeAction, installAction)
	} else {
		// bestEffort: independent groups at the same order, so a remove failure does
		// not prevent install from running.
		actionPlan.insertOperation(vmAppIncoming.Order, removeAction)
		actionPlan.insertOperation(vmAppIncoming.Order, installAction)
	}
}

// recordRetryOutcome records the attempted/error outcome of a retry remove or install
// action, if act is part of a tracked retry request. It is a no-op for every other
// action.
func (actionPlan *ActionPlan) recordRetryOutcome(act *action, err error) {
	rt, ok := actionPlan.retryActionTracking[act]
	if !ok {
		return
	}
	switch act.actionToPerform {
	case packageregistry.RetryRemove:
		rt.removeAttempted = true
		rt.removeErr = err
	case packageregistry.RetryInstall:
		rt.installAttempted = true
		rt.installErr = err
	}
}

func (actionPlan *ActionPlan) insertOperation(order *int, dependentActions1 ...*action) {
	if order == nil {
		actionPlan.unorderedOperations = append(actionPlan.unorderedOperations, dependentActions1)
	} else {
		orderedActions, present := actionPlan.orderedOperations[*order]
		if present {
			actionPlan.orderedOperations[*order] = append(orderedActions, dependentActions1)
		} else {
			actionPlan.orderedOperations[*order] = []dependentActions{dependentActions1}
			actionPlan.sortedOrder = append(actionPlan.sortedOrder, *order)
		}
	}
}

func (actionPlan *ActionPlan) Execute(registryHandler packageregistry.IPackageRegistry, eem *extensionevents.ExtensionEventManager, commandHandler commandhandler.ICommandHandler) (*ExecuteError, IResult) {
	var executeError *ExecuteError = &ExecuteError{failedDeploymentErr: nil, combinedExecuteErrors: nil}
	// registry will be mutated and written to disk so that we can keep track of all the actions that have happened
	registry, err := registryHandler.GetExistingPackages()
	if err != nil {
		return executeError, StatusErrorMessage(err.Error())
	}
	executionResult := make(PackageOperationResults, 0)

	// Persist retry registry stamps (recording that a retry for a missing application
	// has been handled) and report the corresponding skips. This must happen even if
	// nothing else in this run touches the registry.
	if len(actionPlan.retryRegistryStamps) > 0 {
		for _, stamp := range actionPlan.retryRegistryStamps {
			registry[stamp.ApplicationName] = stamp
		}
		if err := registryHandler.WriteToDisk(registry); err != nil {
			executeError.combinedExecuteErrors = extensionerrors.CombineErrors(executeError.combinedExecuteErrors, err)
		}
	}
	for _, skip := range actionPlan.retrySkips {
		executionResult = append(executionResult, PackageOperationResult{
			PackageName:                     skip.request.ApplicationName,
			Operation:                       skip.request.ActionName,
			Result:                          fmt.Sprintf("Skipped: %s", skip.reason),
			TreatFailureAsDeploymentFailure: skip.request.TreatFailureAsDeploymentFailure,
			Timestamp:                       skip.request.Timestamp,
		})
	}

	// handle unordered implicit uninstalls
	for _, act := range actionPlan.unorderedImplicitUninstalls {
		newError := actionPlan.executeHelper(registryHandler, commandHandler, registry, act, eem)
		appendExecutionResult(&executionResult, act, newError)
		executeError.update(act, newError)
	}

	// handle ordered operations
	var atLeastOneActionFailed = false
	var actionFailedAtOrder = math.MaxInt32
	for _, order := range actionPlan.sortedOrder {
		actionsInTheSameOrder := actionPlan.orderedOperations[order]
		for _, depActions := range actionsInTheSameOrder {
			for _, act := range depActions {
				// if we encountered and error in the past, skip all the operations for a higher order
				if atLeastOneActionFailed && order > actionFailedAtOrder {
					actionPlan.logger.Warn("Skipping application %v because a previous application failed", act.vmAppPackage.ApplicationName)
					appName := act.vmAppPackage.ApplicationName
					currentVmApp := act.vmAppPackage
					registry[appName] = &currentVmApp
					currentVmApp.OngoingOperation = packageregistry.Skipped
					currentVmApp.Result = "skipped, lower order operation failed"

					appendExecutionResultExplicit(&executionResult, act, "Skipped, lower order operation failed")

					err = registryHandler.WriteToDisk(registry)
					if err != nil {
						executeError.combinedExecuteErrors = extensionerrors.CombineErrors(executeError.combinedExecuteErrors, err)
						return executeError, &executionResult
					}
					break
				}

				newError := actionPlan.executeHelper(registryHandler, commandHandler, registry, act, eem)
				executeError.update(act, newError)
				appendExecutionResult(&executionResult, act, newError)
				actionPlan.recordRetryOutcome(act, newError)

				if newError != nil {
					actionPlan.logger.Warn("Application %v failed. Skipping the remaining applications", act.vmAppPackage.ApplicationName)
					atLeastOneActionFailed = true
					actionFailedAtOrder = order
					// no need to execute the remaining dependent operations
					break
				}
			}
		}
	}

	// handle remaining unordered operations
	for _, depActions := range actionPlan.unorderedOperations {
		for _, act := range depActions {
			newError := actionPlan.executeHelper(registryHandler, commandHandler, registry, act, eem)
			executeError.update(act, newError)
			appendExecutionResult(&executionResult, act, newError)
			actionPlan.recordRetryOutcome(act, newError)

			if newError != nil {
				actionPlan.logger.Warn("Application %v failed. Skipping the remaining applications", act.vmAppPackage.ApplicationName)
				break // will skip the remaining dependant actions
			}
		}
	}

	// Summarize each terminal retry request into one additional "retry" operation
	// result (alongside the remove/install phase results already appended above), and
	// persist LastRetryTickCount for each so it is not reconsidered on a later enable.
	// A request interrupted by a reboot is deliberately left non-terminal here (see
	// retryTracking.terminal): the application registry already retains its
	// in-progress phase and reboot count via the normal reboot-handling path in
	// executeHelper.
	tickCountsUpdated := false
	for _, appName := range actionPlan.retryTrackingOrder {
		rt := actionPlan.retryTrackingByApp[appName]
		if !rt.terminal() {
			continue
		}
		executionResult = append(executionResult, PackageOperationResult{
			PackageName:                     rt.request.ApplicationName,
			AppVersion:                      rt.targetVersion,
			Operation:                       rt.request.ActionName,
			Result:                          rt.outcomeResult(),
			TreatFailureAsDeploymentFailure: rt.request.TreatFailureAsDeploymentFailure,
			Timestamp:                       rt.request.Timestamp,
		})
		if entry, ok := registry[appName]; ok {
			entry.LastRetryTickCount = rt.request.TickCount
			tickCountsUpdated = true
		}
	}
	if tickCountsUpdated {
		if err := registryHandler.WriteToDisk(registry); err != nil {
			executeError.combinedExecuteErrors = extensionerrors.CombineErrors(executeError.combinedExecuteErrors, err)
		}
	}

	eem.SetPrefix("")

	return executeError, &executionResult
}
