package devel

import (
	"context"
	"time"
)

// The unexported seams the tests drive.
const (
	RepairAfter = repairAfter
	HelmTimeout = helmTimeout
)

// CheckFunc is the question a poll asks.
type CheckFunc = checkFunc

// WaitFor is waitFor, whose timeout and period the test sets.
func WaitFor(ctx context.Context, what string, timeout, interval time.Duration, check CheckFunc) error {
	return waitFor(ctx, what, timeout, interval, check)
}

var (
	LaneOf       = laneOf
	HelmArgs     = helmArgs
	ListArgs     = listArgs
	FromEnvIn    = fromEnv
	HelmVersion  = helmVersion
	WaitDatabase = waitDatabase
	WaitRollout  = waitRollout
)
