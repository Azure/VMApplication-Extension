// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package actionplan

import (
	"context"
	"os/exec"
	"strings"
	"time"

	"github.com/pkg/errors"
)

var systemShutdownInProgress = func() (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "systemctl", "is-system-running").Output()
	if ctx.Err() != nil {
		return false, errors.Wrap(ctx.Err(), "checking system shutdown state")
	}
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
			return false, errors.Wrap(err, "checking system shutdown state")
		}
	}
	switch state := strings.TrimSpace(string(output)); state {
	case "stopping":
		return true, nil
	case "initializing", "starting", "running", "degraded", "maintenance", "offline":
		return false, nil
	default:
		return false, errors.Errorf("unrecognized system shutdown state %q", state)
	}
}
