// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package customactionplan

import (
	"testing"

	"github.com/Azure/VMApplication-Extension/internal/extdeserialization"
	"github.com/Azure/VMApplication-Extension/internal/packageregistry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func retrySetting(appName string, order *int, treatFailureAsDeploymentFailure bool, actions ...*extdeserialization.ActionSetting) *extdeserialization.VmAppSetting {
	return &extdeserialization.VmAppSetting{
		ApplicationName:                 appName,
		Order:                           order,
		TreatFailureAsDeploymentFailure: treatFailureAsDeploymentFailure,
		Actions:                         actions,
	}
}

func retryAction(tickCount uint64, policy string) *extdeserialization.ActionSetting {
	return &extdeserialization.ActionSetting{
		ActionName:   packageregistry.RetryActionName,
		ActionScript: "this script must never run",
		Timestamp:    "20240101T000000Z",
		TickCount:    tickCount,
		Parameters: []extdeserialization.ActionParameter{
			{ParameterName: packageregistry.RetryRemovalPolicyParameterName, ParameterValue: policy},
		},
	}
}

func ordinaryAction(name string, tickCount uint64) *extdeserialization.ActionSetting {
	return &extdeserialization.ActionSetting{
		ActionName:   name,
		ActionScript: "echo hello",
		Timestamp:    "20240101T000000Z",
		TickCount:    tickCount,
		Parameters:   []extdeserialization.ActionParameter{},
	}
}

// A valid retry action must be extracted into a RetryRequest and removed from the
// settings seen by the ordinary custom-action pipeline, leaving other actions intact.
func TestExtractRetryRequests_ValidRequestIsExtractedAndRemoved(t *testing.T) {
	settings := extdeserialization.VmAppProtectedSettings{
		retrySetting("app1", &one, true, retryAction(100, "required"), ordinaryAction("logging", 50)),
	}

	filtered, requests, err := ExtractRetryRequests(settings, extLogger)
	require.NoError(t, err)
	require.Len(t, requests, 1)
	assert.Equal(t, "app1", requests[0].ApplicationName)
	assert.Equal(t, packageregistry.RetryActionName, requests[0].ActionName)
	assert.Equal(t, uint64(100), requests[0].TickCount)
	assert.Equal(t, "20240101T000000Z", requests[0].Timestamp)
	assert.Equal(t, packageregistry.RetryRemovalRequired, requests[0].RemovalPolicy)
	assert.True(t, requests[0].TreatFailureAsDeploymentFailure)

	require.Len(t, filtered, 1)
	require.Len(t, filtered[0].Actions, 1)
	assert.Equal(t, "logging", filtered[0].Actions[0].ActionName)
}

func TestExtractRetryRequests_AllThreePoliciesParse(t *testing.T) {
	for _, policy := range []struct {
		value    string
		expected packageregistry.RetryRemovalPolicy
	}{
		{"none", packageregistry.RetryRemovalNone},
		{"bestEffort", packageregistry.RetryRemovalBestEffort},
		{"required", packageregistry.RetryRemovalRequired},
	} {
		settings := extdeserialization.VmAppProtectedSettings{
			retrySetting("app1", &one, false, retryAction(100, policy.value)),
		}
		_, requests, err := ExtractRetryRequests(settings, extLogger)
		require.NoError(t, err)
		require.Len(t, requests, 1)
		assert.Equal(t, policy.expected, requests[0].RemovalPolicy)
	}
}

func TestExtractRetryRequests_MissingParameterIsRejected(t *testing.T) {
	action := &extdeserialization.ActionSetting{
		ActionName: packageregistry.RetryActionName,
		TickCount:  100,
		Parameters: []extdeserialization.ActionParameter{},
	}
	settings := extdeserialization.VmAppProtectedSettings{retrySetting("app1", &one, false, action)}
	_, _, err := ExtractRetryRequests(settings, extLogger)
	assert.Error(t, err)
}

func TestExtractRetryRequests_UnknownParameterIsRejected(t *testing.T) {
	action := &extdeserialization.ActionSetting{
		ActionName: packageregistry.RetryActionName,
		TickCount:  100,
		Parameters: []extdeserialization.ActionParameter{
			{ParameterName: "somethingElse", ParameterValue: "required"},
		},
	}
	settings := extdeserialization.VmAppProtectedSettings{retrySetting("app1", &one, false, action)}
	_, _, err := ExtractRetryRequests(settings, extLogger)
	assert.Error(t, err)
}

func TestExtractRetryRequests_DuplicateParameterIsRejected(t *testing.T) {
	action := &extdeserialization.ActionSetting{
		ActionName: packageregistry.RetryActionName,
		TickCount:  100,
		Parameters: []extdeserialization.ActionParameter{
			{ParameterName: packageregistry.RetryRemovalPolicyParameterName, ParameterValue: "required"},
			{ParameterName: packageregistry.RetryRemovalPolicyParameterName, ParameterValue: "none"},
		},
	}
	settings := extdeserialization.VmAppProtectedSettings{retrySetting("app1", &one, false, action)}
	_, _, err := ExtractRetryRequests(settings, extLogger)
	assert.Error(t, err)
}

func TestExtractRetryRequests_ExtraUnrelatedParameterIsRejected(t *testing.T) {
	action := &extdeserialization.ActionSetting{
		ActionName: packageregistry.RetryActionName,
		TickCount:  100,
		Parameters: []extdeserialization.ActionParameter{
			{ParameterName: packageregistry.RetryRemovalPolicyParameterName, ParameterValue: "required"},
			{ParameterName: "extra", ParameterValue: "whatever"},
		},
	}
	settings := extdeserialization.VmAppProtectedSettings{retrySetting("app1", &one, false, action)}
	_, _, err := ExtractRetryRequests(settings, extLogger)
	assert.Error(t, err)
}

func TestExtractRetryRequests_InvalidPolicyValueIsRejected(t *testing.T) {
	settings := extdeserialization.VmAppProtectedSettings{
		retrySetting("app1", &one, false, retryAction(100, "not-a-real-policy")),
	}
	_, _, err := ExtractRetryRequests(settings, extLogger)
	assert.Error(t, err)
}

func TestExtractRetryRequests_MultiplePendingForSameAppIsRejected(t *testing.T) {
	settings := extdeserialization.VmAppProtectedSettings{
		retrySetting("app1", &one, false, retryAction(100, "required"), retryAction(200, "none")),
	}
	_, _, err := ExtractRetryRequests(settings, extLogger)
	assert.Error(t, err)
}

func TestExtractRetryRequests_DifferentApplicationsEachAllowedOneRetry(t *testing.T) {
	settings := extdeserialization.VmAppProtectedSettings{
		retrySetting("app1", &one, false, retryAction(100, "required")),
		retrySetting("app2", &one, false, retryAction(200, "bestEffort")),
	}
	_, requests, err := ExtractRetryRequests(settings, extLogger)
	require.NoError(t, err)
	assert.Len(t, requests, 2)
}

func TestExtractRetryRequests_NoRetryActionsLeavesSettingsAndActionsUnchanged(t *testing.T) {
	settings := extdeserialization.VmAppProtectedSettings{
		retrySetting("app1", &one, false, ordinaryAction("logging", 50)),
	}
	filtered, requests, err := ExtractRetryRequests(settings, extLogger)
	require.NoError(t, err)
	assert.Empty(t, requests)
	require.Len(t, filtered[0].Actions, 1)
	assert.Equal(t, "logging", filtered[0].Actions[0].ActionName)
}

func TestExtractRetryRequests_NoApplicationsReturnsEmptyResults(t *testing.T) {
	filtered, requests, err := ExtractRetryRequests(extdeserialization.VmAppProtectedSettings{}, extLogger)
	require.NoError(t, err)
	assert.Empty(t, requests)
	assert.Empty(t, filtered)
}

// Changing the single RetryActionName variable must be sufficient to retarget the
// reserved name, with no other code change required, and the previous literal name
// reverts to ordinary custom-action handling once it is no longer reserved.
func TestExtractRetryRequests_AlternateReservedNameIsConfigurable(t *testing.T) {
	original := packageregistry.RetryActionName
	packageregistry.RetryActionName = "reinstall"
	t.Cleanup(func() { packageregistry.RetryActionName = original })

	action := &extdeserialization.ActionSetting{
		ActionName: "reinstall",
		TickCount:  100,
		Parameters: []extdeserialization.ActionParameter{
			{ParameterName: packageregistry.RetryRemovalPolicyParameterName, ParameterValue: "none"},
		},
	}
	settings := extdeserialization.VmAppProtectedSettings{retrySetting("app1", &one, false, action)}
	filtered, requests, err := ExtractRetryRequests(settings, extLogger)
	require.NoError(t, err)
	require.Len(t, requests, 1)
	assert.Equal(t, "reinstall", requests[0].ActionName)
	assert.Empty(t, filtered[0].Actions)

	ordinarySettings := extdeserialization.VmAppProtectedSettings{
		retrySetting("app2", &one, false, ordinaryAction("retry", 50)),
	}
	filtered2, requests2, err := ExtractRetryRequests(ordinarySettings, extLogger)
	require.NoError(t, err)
	assert.Empty(t, requests2)
	require.Len(t, filtered2[0].Actions, 1)
	assert.Equal(t, "retry", filtered2[0].Actions[0].ActionName)
}
