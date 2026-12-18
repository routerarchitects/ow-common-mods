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

	"github.com/routerarchitects/ow-common-mods/servicerpc/common"
	"github.com/routerarchitects/ra-common-mods/apperror"
)

const serviceName = "owsec"

type SecurityClient struct {
	deps *common.ServiceRPCBase
}

func NewSecurityClient(deps *common.ServiceRPCBase) (*SecurityClient, error) {
	if deps == nil {
		return nil, apperror.New(apperror.CodeInternal, "dependencies cannot be nil")
	}
	return &SecurityClient{
		deps: deps,
	}, nil
}

// ValidateToken validates a regular (non-subscriber) token by calling the
// security service's /api/v1/validateToken endpoint.
// Caller must pass ctx with timeout/deadline.
func (s *SecurityClient) ValidateToken(ctx context.Context, rawToken string) error {
	_, err := s.validateToken(ctx, rawToken, false)
	return err
}

// ValidateTokenWithIdentity validates a regular token and returns its account identity.
func (s *SecurityClient) ValidateTokenWithIdentity(ctx context.Context, rawToken string) (*AuthIdentity, error) {
	return s.validateToken(ctx, rawToken, true)
}

func (s *SecurityClient) validateToken(ctx context.Context, rawToken string, withIdentity bool) (*AuthIdentity, error) {
	token := strings.TrimSpace(rawToken)
	if token == "" {
		return nil, apperror.New(apperror.CodeUnauthorized, "unauthorized")
	}

	tokenResp, tokenErr := s.deps.Send(ctx, http.MethodGet, "/api/v1/validateToken?token="+url.QueryEscape(token), nil, serviceName)
	if tokenResp != nil {
		defer tokenResp.Close()
	}

	if tokenErr != nil {
		s.deps.Logger().With("service", serviceName, "operation", "validateToken").Error("validation request failed")
		return nil, tokenErr
	}

	if tokenResp == nil {
		return nil, apperror.New(apperror.CodeInternal, "token validation response is empty")
	}

	if tokenResp.StatusCode() == http.StatusOK {
		if withIdentity {
			return decodeIdentity(tokenResp.Body())
		}
		return nil, nil
	}

	if isInvalidTokenStatus(tokenResp.StatusCode()) {
		return nil, apperror.New(apperror.CodeUnauthorized, "unauthorized")
	}

	return nil, apperror.New(apperror.CodeInternal, fmt.Sprintf("token validation failed (token=%d)", tokenResp.StatusCode()))
}

func isInvalidTokenStatus(status int) bool {
	return status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusNotFound
}

func (s *SecurityClient) ValidateAPIKey(ctx context.Context, apiKey string) error {
	_, err := s.validateAPIKey(ctx, apiKey, false)
	return err
}

// ValidateAPIKeyWithIdentity validates a public API key and returns its owner's identity.
func (s *SecurityClient) ValidateAPIKeyWithIdentity(ctx context.Context, apiKey string) (*AuthIdentity, error) {
	return s.validateAPIKey(ctx, apiKey, true)
}

func (s *SecurityClient) validateAPIKey(ctx context.Context, apiKey string, withIdentity bool) (*AuthIdentity, error) {
	trimmedAPIKey := strings.TrimSpace(apiKey)
	if trimmedAPIKey == "" {
		return nil, apperror.New(apperror.CodeUnauthorized, "unauthorized")
	}

	resp, err := s.deps.Send(ctx, http.MethodGet, "/api/v1/validateApiKey?apikey="+url.QueryEscape(trimmedAPIKey), nil, serviceName)
	if resp != nil {
		defer resp.Close()
	}

	if err != nil {
		s.deps.Logger().With("service", serviceName, "operation", "validateAPIKey").Error("validation request failed")
		return nil, err
	}

	if resp == nil {
		s.deps.Logger().With("service", serviceName, "operation", "validateAPIKey").Error("validation response is empty")
		return nil, apperror.New(apperror.CodeInternal, "api key validation response is empty")
	}

	if resp.StatusCode() == http.StatusOK {
		if withIdentity {
			return decodeIdentity(resp.Body())
		}
		return nil, nil
	}

	if isInvalidTokenStatus(resp.StatusCode()) {
		s.deps.Logger().With("service", serviceName, "operation", "validateAPIKey", "status", resp.StatusCode()).Error("api key validation failed")
		return nil, apperror.New(apperror.CodeUnauthorized, "unauthorized")
	}

	s.deps.Logger().With("service", serviceName, "operation", "validateAPIKey", "status", resp.StatusCode()).Error("api key validation failed")
	return nil, apperror.New(apperror.CodeInternal, fmt.Sprintf("api key validation failed (status=%d)", resp.StatusCode()))
}
