// SPDX-License-Identifier: AGPL-3.0 OR LicenseRef-Commercial
// Copyright (c) 2025 Infernet Systems Pvt Ltd
// Portions copyright (c) Telecom Infra Project (TIP), BSD-3-Clause

package owgw

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

var (
	// ErrGatewayRouting indicates the supplied gateway endpoint could not be pinned.
	ErrGatewayRouting = errors.New("could not route OWGW upgrade to the requested gateway")
	// ErrDeviceNotConnected indicates that OWGW could not confirm a WebSocket send.
	ErrDeviceNotConnected = errors.New("device not connected")
	// ErrDeviceIsAlreadyBusy indicates a conflicting command on the device.
	ErrDeviceIsAlreadyBusy = errors.New("device is already busy")
)

// HTTPError is a gateway HTTP rejection. The Error fields preserve gateway
// admission details when present.
type HTTPError struct {
	StatusCode       int    `json:"-"`
	ErrorCode        *int   `json:"ErrorCode"`
	ErrorDescription string `json:"ErrorDescription"`
	ErrorDetails     string `json:"ErrorDetails"`
}

func (e *HTTPError) Error() string {
	if cause := e.Unwrap(); cause != nil {
		return fmt.Sprintf("OWGW upgrade returned HTTP %d: %s", e.StatusCode, cause)
	}
	return fmt.Sprintf("OWGW upgrade returned HTTP %d", e.StatusCode)
}

func (e *HTTPError) Unwrap() error {
	switch {
	case e.StatusCode != http.StatusBadRequest:
		return nil
	case strings.HasPrefix(e.ErrorDescription, "1033:"):
		return ErrDeviceNotConnected
	case strings.HasPrefix(e.ErrorDescription, "1145:"):
		return ErrDeviceIsAlreadyBusy
	default:
		return nil
	}
}

func gatewayHTTPError(statusCode int, body []byte) *HTTPError {
	var response HTTPError
	if err := json.Unmarshal(body, &response); err != nil {
		return &HTTPError{StatusCode: statusCode}
	}
	response.StatusCode = statusCode
	return &response
}

// DeviceCommandError reports a device rejection or an invalid device reply.
type DeviceCommandError struct {
	Result CommandResponse
}

func (e *DeviceCommandError) Error() string {
	return fmt.Sprintf("OWGW reported a failed upgrade command (device code %d)", e.Result.ErrorCode)
}

// UnexpectedCommandResultError reports a successful HTTP response whose body
// does not confirm the requested outcome. Result holds any decoded command data.
type UnexpectedCommandResultError struct {
	Result CommandResponse
	reason string
}

func (e *UnexpectedCommandResultError) Error() string {
	return "unexpected OWGW upgrade result: " + e.reason
}
