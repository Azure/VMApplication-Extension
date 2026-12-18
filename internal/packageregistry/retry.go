// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package packageregistry

// RetryActionName is the reserved custom action name that triggers a VM application
// retry (reinstall, optionally preceded by a remove) via the lifecycle action plan,
// instead of executing a customer-provided script. If CRP sends a different reserved
// name, change this single variable; every component that recognizes a retry action
// compares against it, so no other source location needs to change.
var RetryActionName = "Microsoft.Retry"

// RetryRemovalPolicyParameterName is the name of the single required parameter on a
// retry custom action that selects its RetryRemovalPolicy.
const RetryRemovalPolicyParameterName = "removalPolicy"

// RetryRemovalPolicy controls whether/how a retry attempts to remove the application
// before reinstalling it.
type RetryRemovalPolicy int

const (
	RetryRemovalUnspecified RetryRemovalPolicy = iota
	// RetryRemovalNone runs only the install command.
	RetryRemovalNone
	// RetryRemovalBestEffort attempts the remove command first, but proceeds to install
	// even if removal fails.
	RetryRemovalBestEffort
	// RetryRemovalRequired attempts the remove command first and only installs if that
	// removal succeeds.
	RetryRemovalRequired
)

func (policy RetryRemovalPolicy) ToString() string {
	switch policy {
	case RetryRemovalNone:
		return "none"
	case RetryRemovalBestEffort:
		return "bestEffort"
	case RetryRemovalRequired:
		return "required"
	default:
		return "unspecified"
	}
}

// ParseRetryRemovalPolicy parses the string value of a removalPolicy parameter. The
// second return value is false if value does not match a known policy.
func ParseRetryRemovalPolicy(value string) (RetryRemovalPolicy, bool) {
	switch value {
	case "none":
		return RetryRemovalNone, true
	case "bestEffort":
		return RetryRemovalBestEffort, true
	case "required":
		return RetryRemovalRequired, true
	default:
		return RetryRemovalUnspecified, false
	}
}

// RetryRequest is a validated request, extracted from a VM application's custom
// actions, to retry that application's install via the lifecycle action plan rather
// than through the ordinary custom-action script pipeline.
type RetryRequest struct {
	ApplicationName string
	// ActionName is the actual reserved action name that was matched (normally the
	// current value of RetryActionName), retained for status reporting.
	ActionName                      string
	Timestamp                       string
	TickCount                       uint64
	RemovalPolicy                   RetryRemovalPolicy
	TreatFailureAsDeploymentFailure bool
}
