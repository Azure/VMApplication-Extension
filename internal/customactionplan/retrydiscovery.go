// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package customactionplan

import (
	"github.com/Azure/VMApplication-Extension/internal/extdeserialization"
	"github.com/Azure/VMApplication-Extension/internal/packageregistry"
	"github.com/Azure/azure-extension-platform/pkg/logging"
	"github.com/pkg/errors"
)

// ExtractRetryRequests scans settings for reserved retry custom actions (see
// packageregistry.RetryActionName), validates them, and removes them from the
// returned settings so the ordinary custom-action pipeline never sees or executes
// their script. It returns the filtered settings alongside one validated
// RetryRequest per application that has a pending retry action.
//
// This is a pure, stateless extraction: it only validates the shape of the settings
// themselves (reserved name match, parameter correctness, at most one pending retry
// per application in this settings blob). It deliberately does not consult the
// current application registry, so it does not decide whether a request has already
// been handled or whether its target application exists; that eligibility check
// happens later, against the registry, in actionplan.New.
func ExtractRetryRequests(settings extdeserialization.VmAppProtectedSettings, logger *logging.ExtensionLogger) (extdeserialization.VmAppProtectedSettings, []packageregistry.RetryRequest, error) {
	filtered := make(extdeserialization.VmAppProtectedSettings, 0, len(settings))
	requests := make([]packageregistry.RetryRequest, 0)

	for _, appSetting := range settings {
		if appSetting == nil || len(appSetting.Actions) == 0 {
			filtered = append(filtered, appSetting)
			continue
		}

		keptActions := make([]*extdeserialization.ActionSetting, 0, len(appSetting.Actions))
		sawRetryForThisApp := false
		for _, action := range appSetting.Actions {
			if action == nil || action.ActionName != packageregistry.RetryActionName {
				keptActions = append(keptActions, action)
				continue
			}

			if sawRetryForThisApp {
				return nil, nil, errors.Errorf(
					"application %q has more than one pending %q action; only one retry request may be pending per application",
					appSetting.ApplicationName, packageregistry.RetryActionName)
			}
			sawRetryForThisApp = true

			policy, err := parseRetryRemovalPolicyParameter(appSetting.ApplicationName, action)
			if err != nil {
				return nil, nil, err
			}

			logger.Info("discovered retry action for application %v, tickCount %v, removalPolicy %v",
				appSetting.ApplicationName, action.TickCount, policy.ToString())

			requests = append(requests, packageregistry.RetryRequest{
				ApplicationName:                 appSetting.ApplicationName,
				ActionName:                      action.ActionName,
				Timestamp:                       action.Timestamp,
				TickCount:                       action.TickCount,
				RemovalPolicy:                   policy,
				TreatFailureAsDeploymentFailure: appSetting.TreatFailureAsDeploymentFailure,
			})
			// deliberately not appended to keptActions: the retry action's script must
			// never be executed by the ordinary custom-action pipeline.
		}

		newSetting := *appSetting
		newSetting.Actions = keptActions
		filtered = append(filtered, &newSetting)
	}

	return filtered, requests, nil
}

func parseRetryRemovalPolicyParameter(applicationName string, action *extdeserialization.ActionSetting) (packageregistry.RetryRemovalPolicy, error) {
	if len(action.Parameters) != 1 || action.Parameters[0].ParameterName != packageregistry.RetryRemovalPolicyParameterName {
		return packageregistry.RetryRemovalUnspecified, errors.Errorf(
			"application %q: %q action requires exactly one parameter named %q",
			applicationName, packageregistry.RetryActionName, packageregistry.RetryRemovalPolicyParameterName)
	}

	policy, ok := packageregistry.ParseRetryRemovalPolicy(action.Parameters[0].ParameterValue)
	if !ok {
		return packageregistry.RetryRemovalUnspecified, errors.Errorf(
			"application %q: %q action has invalid %q value %q",
			applicationName, packageregistry.RetryActionName, packageregistry.RetryRemovalPolicyParameterName, action.Parameters[0].ParameterValue)
	}

	return policy, nil
}
