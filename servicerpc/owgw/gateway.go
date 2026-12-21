// SPDX-License-Identifier: AGPL-3.0 OR LicenseRef-Commercial
// Copyright (c) 2025 Infernet Systems Pvt Ltd
// Portions copyright (c) Telecom Infra Project (TIP), BSD-3-Clause

package owgw

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"unicode"

	"github.com/google/uuid"
	"github.com/routerarchitects/ow-common-mods/servicerpc/common"
	"github.com/routerarchitects/ra-common-mods/apperror"
)

const serviceName = "owgw"

// GatewayClient submits firmware upgrade commands to OWGW.
type GatewayClient struct {
	deps *common.ServiceRPCBase
}

// NewGatewayClient constructs a client with shared service RPC dependencies.
func NewGatewayClient(deps *common.ServiceRPCBase) (*GatewayClient, error) {
	if deps == nil {
		return nil, apperror.New(apperror.CodeInternal, "dependencies cannot be nil")
	}
	return &GatewayClient{deps: deps}, nil
}

// SendFirmwareUpgradeCommand submits at most one upgrade request through OWGW.
// An RPC timeout or cancellation leaves delivery unconfirmed. CommandTimedOut
// is a gateway-confirmed send whose device acknowledgement window elapsed.
func (c *GatewayClient) SendFirmwareUpgradeCommand(ctx context.Context, req UpgradeCommandRequest, opts ...common.CallOption) (*CommandResponse, error) {
	if c == nil || c.deps == nil {
		return nil, apperror.New(apperror.CodeInternal, "gateway client is not initialized")
	}
	if ctx == nil {
		return nil, apperror.New(apperror.CodeInvalidInput, "context is required")
	}
	if req.OnlineOnly && req.When != 0 {
		return nil, apperror.New(apperror.CodeInvalidInput, "online-only upgrade requires when to be zero")
	}
	if strings.TrimSpace(req.SerialNumber) == "" || req.SerialNumber == "." || req.SerialNumber == ".." || strings.ContainsAny(req.SerialNumber, "/\\") {
		return nil, apperror.New(apperror.CodeInvalidInput, "serial number must be a single path segment")
	}
	if strings.TrimSpace(req.URI) == "" {
		return nil, apperror.New(apperror.CodeInvalidInput, "firmware URI is required")
	}
	if req.FirmwareSignature != "" && strings.ContainsFunc(req.FirmwareSignature, unicode.IsSpace) {
		return nil, apperror.New(apperror.CodeInvalidInput, "firmware signature must not contain whitespace")
	}

	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	path := "/api/v1/device/" + url.PathEscape(req.SerialNumber) + "/upgrade"
	if req.FirmwareSignature != "" {
		path += "?FWsignature=" + url.QueryEscape(req.FirmwareSignature)
	}
	deps := c.deps
	if req.GatewayEndpoint != "" {
		deps, err = c.deps.PinEndpoint(ctx, serviceName, req.GatewayEndpoint)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil, err
			}
			return nil, fmt.Errorf("%w: %w", ErrGatewayRouting, err)
		}
	}
	resp, err := deps.SendPrivate(ctx, http.MethodPost, path, bytes.NewReader(body), serviceName, opts...)
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, apperror.New(apperror.CodeInternal, "OWGW upgrade returned no response")
	}
	defer resp.Close()

	return upgradeResult(resp.StatusCode(), resp.Body(), req.OnlineOnly)
}

func upgradeResult(statusCode int, body []byte, onlineOnly bool) (*CommandResponse, error) {
	if statusCode != http.StatusOK && statusCode != http.StatusBadRequest {
		return nil, gatewayHTTPError(statusCode, body)
	}

	var wire struct {
		CommandResponse
		ErrorCode *uint64 `json:"errorCode"`
	}
	err := json.Unmarshal(body, &wire)
	result := wire.CommandResponse
	if wire.ErrorCode != nil {
		result.ErrorCode = *wire.ErrorCode
	}
	if err == nil && result.Status == CommandFailed {
		// Legacy gateways can report a failed device reply with HTTP 200 and code zero.
		if !onlineOnly && validCommandUUID(result.UUID) {
			return nil, &DeviceCommandError{Result: result}
		}
		if onlineOnly && validCommandUUID(result.UUID) && result.Executed > 0 && wire.ErrorCode != nil && result.ErrorCode > 0 {
			return nil, &DeviceCommandError{Result: result}
		}
		return nil, &UnexpectedCommandResultError{Result: result, reason: "incomplete or uncertain device failure response"}
	}
	if statusCode == http.StatusBadRequest {
		return nil, gatewayHTTPError(statusCode, body)
	}
	if err != nil {
		return nil, &UnexpectedCommandResultError{Result: result, reason: "invalid command response JSON"}
	}

	switch result.Status {
	case CommandCompleted, CommandTimedOut:
		if validCommandUUID(result.UUID) && result.Executed > 0 && wire.ErrorCode != nil && result.ErrorCode == 0 {
			return &result, nil
		}
		return nil, &UnexpectedCommandResultError{Result: result, reason: "missing confirmation of a successful send"}
	case CommandPending:
		if onlineOnly {
			return nil, &UnexpectedCommandResultError{Result: result, reason: "gateway reported a pending online-only upgrade"}
		}
		if strings.TrimSpace(result.UUID) != "" {
			return &result, nil
		}
		return nil, &UnexpectedCommandResultError{Result: result, reason: "pending upgrade is missing a command UUID"}
	default:
		return nil, &UnexpectedCommandResultError{Result: result, reason: "unrecognized command status"}
	}
}

func validCommandUUID(value string) bool {
	// Parse also accepts other representations. OWGW returns the hyphenated form.
	if len(value) != len("00000000-0000-0000-0000-000000000000") {
		return false
	}
	id, err := uuid.Parse(value)
	return err == nil && id != uuid.Nil
}
