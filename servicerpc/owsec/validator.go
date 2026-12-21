// SPDX-License-Identifier: AGPL-3.0 OR LicenseRef-Commercial
// Copyright (c) 2025 Infernet Systems Pvt Ltd
// Portions copyright (c) Telecom Infra Project (TIP), BSD-3-Clause

package owsec

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/routerarchitects/ow-common-mods/fiber/middleware/auth"
	"github.com/routerarchitects/ow-common-mods/servicerpc/common"
	"github.com/routerarchitects/ra-common-mods/apperror"
)

const serviceName = "owsec"

type SecurityClient struct {
	deps *common.ServiceRPCBase
}

var _ auth.PublicAuthValidator = (*SecurityClient)(nil)

func NewSecurityClient(deps *common.ServiceRPCBase) (*SecurityClient, error) {
	if deps == nil {
		return nil, apperror.New(apperror.CodeInternal, "dependencies cannot be nil")
	}
	return &SecurityClient{
		deps: deps,
	}, nil
}

// ValidateToken validates a regular token and returns its authenticated caller.
// Caller must pass ctx with timeout/deadline.
func (s *SecurityClient) ValidateToken(ctx context.Context, rawToken string) (auth.Caller, error) {
	token := strings.TrimSpace(rawToken)
	if token == "" {
		return auth.Caller{}, apperror.New(apperror.CodeUnauthorized, "unauthorized")
	}

	tokenResp, tokenErr := s.deps.Send(ctx, http.MethodGet, "/api/v1/validateToken?token="+url.QueryEscape(token), nil, serviceName)
	if tokenResp != nil {
		defer tokenResp.Close()
	}

	if tokenErr != nil {
		s.deps.Logger().With("service", serviceName, "operation", "validateToken").Error("validation request failed")
		return auth.Caller{}, tokenErr
	}

	if tokenResp == nil {
		return auth.Caller{}, apperror.New(apperror.CodeInternal, "token validation response is empty")
	}

	status := tokenResp.StatusCode()
	if status == http.StatusOK {
		return decodeCaller(tokenResp.Body())
	}

	if isCredentialRejection(status) || status == http.StatusNotFound {
		return auth.Caller{}, apperror.New(apperror.CodeUnauthorized, "unauthorized")
	}

	return auth.Caller{}, apperror.New(apperror.CodeInternal, fmt.Sprintf("token validation failed (status=%d)", status))
}

func isCredentialRejection(status int) bool {
	return status == http.StatusUnauthorized || status == http.StatusForbidden
}

// ValidateAPIKey validates a public API key and returns its authenticated caller.
// Caller must pass ctx with timeout/deadline.
func (s *SecurityClient) ValidateAPIKey(ctx context.Context, apiKey string) (auth.Caller, error) {
	trimmedAPIKey := strings.TrimSpace(apiKey)
	if trimmedAPIKey == "" {
		return auth.Caller{}, apperror.New(apperror.CodeUnauthorized, "unauthorized")
	}

	resp, err := s.deps.Send(ctx, http.MethodGet, "/api/v1/validateApiKey?apikey="+url.QueryEscape(trimmedAPIKey), nil, serviceName)
	if resp != nil {
		defer resp.Close()
	}

	if err != nil {
		s.deps.Logger().With("service", serviceName, "operation", "validateAPIKey").Error("validation request failed")
		return auth.Caller{}, err
	}

	if resp == nil {
		s.deps.Logger().With("service", serviceName, "operation", "validateAPIKey").Error("validation response is empty")
		return auth.Caller{}, apperror.New(apperror.CodeInternal, "api key validation response is empty")
	}

	status := resp.StatusCode()
	if status == http.StatusOK {
		return decodeCaller(resp.Body())
	}

	s.deps.Logger().With("service", serviceName, "operation", "validateAPIKey", "status", status).Error("api key validation failed")
	if isCredentialRejection(status) {
		return auth.Caller{}, apperror.New(apperror.CodeUnauthorized, "unauthorized")
	}

	return auth.Caller{}, apperror.New(apperror.CodeInternal, fmt.Sprintf("api key validation failed (status=%d)", status))
}
