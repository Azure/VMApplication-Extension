// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package packageregistry

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// RetryActionName must match the reserved custom action name CRP actually sends.
// If this changes, update this test alongside the variable and the CRP integration
// directives document.
func TestRetryActionName_MatchesCRPReservedName(t *testing.T) {
	assert.Equal(t, "Microsoft.Retry", RetryActionName)
}

func TestParseRetryRemovalPolicy_ValidValues(t *testing.T) {
	cases := []struct {
		value    string
		expected RetryRemovalPolicy
	}{
		{"none", RetryRemovalNone},
		{"bestEffort", RetryRemovalBestEffort},
		{"required", RetryRemovalRequired},
	}
	for _, c := range cases {
		policy, ok := ParseRetryRemovalPolicy(c.value)
		assert.True(t, ok, "expected %q to parse", c.value)
		assert.Equal(t, c.expected, policy)
		assert.Equal(t, c.value, policy.ToString())
	}
}

func TestParseRetryRemovalPolicy_InvalidValue(t *testing.T) {
	_, ok := ParseRetryRemovalPolicy("notAPolicy")
	assert.False(t, ok)

	_, ok = ParseRetryRemovalPolicy("")
	assert.False(t, ok)
}

func TestActionEnum_RetryRemoveAndRetryInstall_ToString(t *testing.T) {
	assert.Equal(t, "RetryRemove", RetryRemove.ToString())
	assert.Equal(t, "RetryInstall", RetryInstall.ToString())
}

// RetryRemove/RetryInstall must be appended after the existing ActionEnum values so
// that integers already persisted to disk by older extension versions keep the same
// meaning.
func TestActionEnum_ExistingValuesPreserveNumericOrder(t *testing.T) {
	assert.EqualValues(t, 0, NoAction)
	assert.EqualValues(t, 1, Install)
	assert.EqualValues(t, 2, Update)
	assert.EqualValues(t, 3, Remove)
	assert.EqualValues(t, 4, RemoveForUpdate)
	assert.EqualValues(t, 5, Failed)
	assert.EqualValues(t, 6, Skipped)
	assert.EqualValues(t, 7, Cleanup)
}
