// SPDX-License-Identifier: AGPL-3.0 OR LicenseRef-Commercial
// Copyright (c) 2025 Infernet Systems Pvt Ltd
// Portions copyright (c) Telecom Infra Project (TIP), BSD-3-Clause

package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/routerarchitects/ra-common-mods/apperror"
)

const (
	defaultInternalNameHeader  = "X-INTERNAL-NAME"
	defaultAPIKeyHeader        = "X-API-KEY"
	defaultAuthorizationHeader = "Authorization"
	defaultBearerPrefix        = "Bearer "
	defaultValidationTimeout   = 5 * time.Second
)

// InternalAPIKeyConfig configures private API-key middleware.
type InternalAPIKeyConfig struct {
	// InternalNameHeader is the header used to identify internal callers.
	// Defaults to X-INTERNAL-NAME.
	InternalNameHeader string
	// APIKeyHeader is the header that carries the caller's API key.
	// Defaults to X-API-KEY.
	APIKeyHeader string

	// ExpectedAPIKey is the static expected API key.
	ExpectedAPIKey string

	// OnUnauthorized customizes unauthorized responses.
	// Defaults to StatusUnauthorized.
	OnUnauthorized func(c fiber.Ctx) error
}

// PublicAuthValidator validates public auth credentials.
// Implementations can also provide identity through PublicTokenIdentityValidator
// and PublicAPIKeyIdentityValidator.
type PublicAuthValidator interface {
	// ValidateToken validates a bearer token.
	// The context passed here is derived from fiber.Ctx.Context() and wrapped with ValidationTimeout.
	ValidateToken(ctx context.Context, token string) error
	// ValidateAPIKey validates an API key.
	// The context passed here is derived from fiber.Ctx.Context() and wrapped with ValidationTimeout.
	ValidateAPIKey(ctx context.Context, apiKey string) error
}

// PublicAuthConfig configures public auth middleware.
type PublicAuthConfig struct {
	// AuthorizationHeader is the header that carries the auth token.
	// Defaults to Authorization.
	AuthorizationHeader string
	// BearerPrefix is trimmed from the start of Authorization header when present.
	// Defaults to "Bearer ".
	BearerPrefix string
	// APIKeyHeader is the header that carries API key credentials.
	// Defaults to X-API-KEY.
	APIKeyHeader string
	// ValidationTimeout bounds each credential validation call.
	// Defaults to 5 seconds when unset or invalid.
	ValidationTimeout time.Duration
	// Validator validates incoming credentials.
	Validator PublicAuthValidator
	// OnUnauthorized customizes unauthorized responses.
	// Defaults to StatusUnauthorized.
	OnUnauthorized func(c fiber.Ctx) error
	// OnValidationError can map validator errors to custom responses.
	// The default handles credential rejection as unauthorized, validation
	// timeouts as gateway timeout, and other validation failures as bad gateway.
	OnValidationError func(c fiber.Ctx, err error) error
}

var (
	ErrMissingExpectedAPIKey = errors.New("auth: ExpectedAPIKey is required")
	ErrMissingValidator      = errors.New("auth: Validator is required")
	errMissingCallerIdentity = errors.New("auth: validation returned no caller ID")
)

// RequireInternalAPIKey validates internal calls using internal-name and API key headers.
func RequireInternalAPIKey(cfg InternalAPIKeyConfig) (fiber.Handler, error) {
	internalHeader := firstNonEmpty(cfg.InternalNameHeader, defaultInternalNameHeader)
	apiKeyHeader := firstNonEmpty(cfg.APIKeyHeader, defaultAPIKeyHeader)
	expected := strings.TrimSpace(cfg.ExpectedAPIKey)
	if expected == "" {
		return nil, ErrMissingExpectedAPIKey
	}
	unauthorized := cfg.OnUnauthorized
	if unauthorized == nil {
		unauthorized = func(c fiber.Ctx) error {
			return c.SendStatus(http.StatusUnauthorized)
		}
	}

	return func(c fiber.Ctx) error {
		internalName := strings.TrimSpace(c.Get(internalHeader))
		if internalName == "" {
			return unauthorized(c)
		}

		got := strings.TrimSpace(c.Get(apiKeyHeader))
		if got == "" {
			return unauthorized(c)
		}

		if !secureEqual(got, expected) {
			return unauthorized(c)
		}

		return c.Next()
	}, nil
}

// RequirePublicAuth validates external/public requests using configured auth method.
func RequirePublicAuth(cfg PublicAuthConfig) (fiber.Handler, error) {
	authorizationHeader := firstNonEmpty(cfg.AuthorizationHeader, defaultAuthorizationHeader)
	bearerPrefix := firstNonEmpty(cfg.BearerPrefix, defaultBearerPrefix)
	apiKeyHeader := firstNonEmpty(cfg.APIKeyHeader, defaultAPIKeyHeader)
	validationTimeout := cfg.ValidationTimeout
	if validationTimeout <= 0 {
		validationTimeout = defaultValidationTimeout
	}
	validator := cfg.Validator
	if validator == nil {
		return nil, ErrMissingValidator
	}
	var validateTokenIdentity, validateAPIKeyIdentity func(context.Context, string) (Caller, error)
	if tokenValidator, ok := validator.(PublicTokenIdentityValidator); ok {
		validateTokenIdentity = tokenValidator.ValidateTokenWithIdentity
	}
	if apiKeyValidator, ok := validator.(PublicAPIKeyIdentityValidator); ok {
		validateAPIKeyIdentity = apiKeyValidator.ValidateAPIKeyWithIdentity
	}
	validate := func(c fiber.Ctx, credential string, withIdentity func(context.Context, string) (Caller, error), legacy func(context.Context, string) error) error {
		requestCtx := c.Context()
		validationCtx, cancel := context.WithTimeout(requestCtx, validationTimeout)
		defer cancel()
		var caller Caller
		var err error
		if withIdentity == nil {
			err = legacy(validationCtx, credential)
		} else {
			caller, err = withIdentity(validationCtx, credential)
		}
		if contextErr := validationCtx.Err(); contextErr != nil && !errors.Is(err, contextErr) {
			return contextErr
		}
		if err != nil || withIdentity == nil {
			return err
		}
		if strings.TrimSpace(caller.ID) == "" {
			return errMissingCallerIdentity
		}
		c.SetContext(context.WithValue(requestCtx, callerContextKey{}, caller))
		return nil
	}
	unauthorized := cfg.OnUnauthorized
	if unauthorized == nil {
		unauthorized = func(c fiber.Ctx) error {
			return c.SendStatus(http.StatusUnauthorized)
		}
	}
	validationFailed := func(c fiber.Ctx, err error, status int) error {
		if err != nil && cfg.OnValidationError != nil {
			return cfg.OnValidationError(c, err)
		}
		if status == http.StatusUnauthorized {
			return unauthorized(c)
		}
		return c.SendStatus(status)
	}

	return func(c fiber.Ctx) error {
		var validationErr error

		apiKey := strings.TrimSpace(c.Get(apiKeyHeader))
		if apiKey != "" {
			err := validate(c, apiKey, validateAPIKeyIdentity, validator.ValidateAPIKey)
			if err == nil {
				return c.Next()
			}
			if status := validationErrorStatus(err, validateAPIKeyIdentity == nil); status != http.StatusUnauthorized {
				return validationFailed(c, err, status)
			}
			validationErr = err
		}

		authHeader := strings.TrimSpace(c.Get(authorizationHeader))
		if authHeader != "" {
			token, ok := extractBearerToken(authHeader, bearerPrefix)
			if ok && token != "" {
				err := validate(c, token, validateTokenIdentity, validator.ValidateToken)
				if err == nil {
					return c.Next()
				}
				if status := validationErrorStatus(err, validateTokenIdentity == nil); status != http.StatusUnauthorized {
					return validationFailed(c, err, status)
				}
				validationErr = errors.Join(validationErr, err)
			}
		}

		return validationFailed(c, validationErr, http.StatusUnauthorized)
	}, nil
}

func validationErrorStatus(err error, legacy bool) int {
	if errors.Is(err, context.DeadlineExceeded) {
		return http.StatusGatewayTimeout
	}
	if errors.Is(err, context.Canceled) {
		return http.StatusBadGateway
	}
	var networkErr net.Error
	if errors.As(err, &networkErr) && networkErr.Timeout() {
		return http.StatusGatewayTimeout
	}
	switch apperror.CodeOf(err) {
	case apperror.CodeUnauthorized, apperror.CodeForbidden:
		return http.StatusUnauthorized
	case apperror.CodeTimeout:
		return http.StatusGatewayTimeout
	case apperror.CodeUnknown:
		// Check other common validator error types below.
	default:
		return http.StatusBadGateway
	}

	var httpErr *fiber.Error
	if errors.As(err, &httpErr) {
		switch httpErr.Code {
		case http.StatusUnauthorized, http.StatusForbidden:
			return http.StatusUnauthorized
		case http.StatusGatewayTimeout:
			return http.StatusGatewayTimeout
		default:
			return http.StatusBadGateway
		}
	}
	if legacy && networkErr == nil {
		// Older validators used plain errors to reject credentials.
		return http.StatusUnauthorized
	}
	return http.StatusBadGateway
}

func secureEqual(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func firstNonEmpty(value, fallback string) string {
	v := strings.TrimSpace(value)
	if v == "" {
		return fallback
	}
	return v
}

func extractBearerToken(authHeader, bearerPrefix string) (string, bool) {
	token := strings.TrimSpace(authHeader)
	prefix := firstNonEmpty(bearerPrefix, defaultBearerPrefix)

	if len(token) < len(prefix) || !strings.EqualFold(token[:len(prefix)], prefix) {
		return "", false
	}

	token = strings.TrimSpace(token[len(prefix):])
	return token, true
}
