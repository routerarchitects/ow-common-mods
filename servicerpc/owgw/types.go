// SPDX-License-Identifier: AGPL-3.0 OR LicenseRef-Commercial
// Copyright (c) 2025 Infernet Systems Pvt Ltd
// Portions copyright (c) Telecom Infra Project (TIP), BSD-3-Clause

package owgw

// UpgradeCommandRequest contains the parameters for an OWGW firmware upgrade.
type UpgradeCommandRequest struct {
	SerialNumber string `json:"serialNumber"`
	URI          string `json:"uri"`
	// When is the requested Unix time in seconds, or zero for immediate dispatch.
	When int64 `json:"when,omitempty"`
	// KeepRedirector inherits the gateway default when nil.
	KeepRedirector *bool `json:"keepRedirector,omitempty"`
	// OnlineOnly requires immediate dispatch to a connected device.
	OnlineOnly bool `json:"onlineOnly,omitempty"`
	// GatewayEndpoint optionally selects a discovered OWGW private HTTPS URL.
	GatewayEndpoint string `json:"-"`
	// FirmwareSignature optionally supplies the pre-computed OWGW FWsignature query parameter.
	FirmwareSignature string `json:"-"`
}

// CommandStatus is the status reported by the gateway.
type CommandStatus string

const (
	CommandCompleted CommandStatus = "completed"
	CommandFailed    CommandStatus = "failed"
	CommandPending   CommandStatus = "pending"
	CommandTimedOut  CommandStatus = "timedout"
)

// CommandResponse contains the gateway's upgrade command result.
type CommandResponse struct {
	UUID         string        `json:"UUID"`
	SerialNumber string        `json:"serialNumber"`
	Command      string        `json:"command"`
	Status       CommandStatus `json:"status"`
	// Executed is the send timestamp in Unix seconds when supplied by the gateway.
	Executed  int64  `json:"executed"`
	ErrorCode uint64 `json:"errorCode"`
	ErrorText string `json:"errorText"`
}
