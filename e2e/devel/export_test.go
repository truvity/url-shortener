package devel

import (
	"context"
	"encoding/json"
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

	MaskAccounts    = maskAccounts
	CredentialError = credentialError
	IdentityReport  = identityReport
	NoACKLine       = noACKLine
)

// FormatACK is formatACK on the JSON of one ACK object.
func FormatACK(raw string) (string, error) {
	var o ackObject
	if err := json.Unmarshal([]byte(raw), &o); err != nil {
		return "", err
	}

	return formatACK(o), nil
}

// CredentialErrors is credentialErrors on the JSON of `get pods`.
func CredentialErrors(podsJSON, logs string) ([]string, error) {
	var pods podList
	if err := json.Unmarshal([]byte(podsJSON), &pods); err != nil {
		return nil, err
	}

	return credentialErrors(pods, logs), nil
}
