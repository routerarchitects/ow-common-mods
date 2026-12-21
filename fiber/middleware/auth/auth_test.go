// SPDX-License-Identifier: AGPL-3.0 OR LicenseRef-Commercial
// Copyright (c) 2025 Infernet Systems Pvt Ltd
// Portions copyright (c) Telecom Infra Project (TIP), BSD-3-Clause

package auth

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/routerarchitects/ra-common-mods/apperror"
)

type validatorStub struct {
	lastToken        string
	lastAPIKey       string
	lastTokenCtx     context.Context
	lastAPIKeyCtx    context.Context
	tokenErr         error
	apiKeyErr        error
	validateTokenFn  func(ctx context.Context, token string) (Caller, error)
	validateAPIKeyFn func(ctx context.Context, apiKey string) (Caller, error)
}

func (v *validatorStub) ValidateToken(ctx context.Context, token string) (Caller, error) {
	v.lastTokenCtx = ctx
	v.lastToken = token
	if v.validateTokenFn != nil {
		return v.validateTokenFn(ctx, token)
	}
	if v.tokenErr != nil {
		return Caller{}, v.tokenErr
	}
	return Caller{ID: "test-user"}, nil
}

func (v *validatorStub) ValidateAPIKey(ctx context.Context, apiKey string) (Caller, error) {
	v.lastAPIKeyCtx = ctx
	v.lastAPIKey = apiKey
	if v.validateAPIKeyFn != nil {
		return v.validateAPIKeyFn(ctx, apiKey)
	}
	if v.apiKeyErr != nil {
		return Caller{}, v.apiKeyErr
	}
	return Caller{ID: "test-user"}, nil
}

func mustInternalAuth(t *testing.T, cfg InternalAPIKeyConfig) fiber.Handler {
	t.Helper()

	handler, err := RequireInternalAPIKey(cfg)
	if err != nil {
		t.Fatalf("RequireInternalAPIKey() error = %v", err)
	}
	return handler
}

func mustPublicAuth(t *testing.T, cfg PublicAuthConfig) fiber.Handler {
	t.Helper()

	handler, err := RequirePublicAuth(cfg)
	if err != nil {
		t.Fatalf("RequirePublicAuth() error = %v", err)
	}
	return handler
}

func TestRequireInternalAPIKey_AllowsValidRequest(t *testing.T) {
	t.Parallel()

	app := fiber.New()
	app.Use(mustInternalAuth(t, InternalAPIKeyConfig{
		ExpectedAPIKey: "secret-key",
	}))
	app.Get("/", func(c fiber.Ctx) error {
		if _, ok := CallerFromContext(c.Context()); ok {
			return errors.New("internal key unexpectedly authenticated a user")
		}
		return c.SendString("ok")
	})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-INTERNAL-NAME", "svc-a")
	req.Header.Set("X-API-KEY", "secret-key")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("app.Test() error = %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "ok" {
		t.Fatalf("body = %q, want %q", string(body), "ok")
	}
}

func TestRequireInternalAPIKey_RejectsMissingInternalHeader(t *testing.T) {
	t.Parallel()

	app := fiber.New()
	app.Use(mustInternalAuth(t, InternalAPIKeyConfig{
		ExpectedAPIKey: "secret-key",
	}))
	app.Get("/", func(c fiber.Ctx) error { return c.SendString("ok") })

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-API-KEY", "secret-key")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("app.Test() error = %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusUnauthorized)
	}
}

func TestRequireInternalAPIKey_RejectsWrongAPIKey(t *testing.T) {
	t.Parallel()

	app := fiber.New()
	app.Use(mustInternalAuth(t, InternalAPIKeyConfig{
		ExpectedAPIKey: "secret-key",
	}))
	app.Get("/", func(c fiber.Ctx) error { return c.SendString("ok") })

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-INTERNAL-NAME", "svc-a")
	req.Header.Set("X-API-KEY", "wrong-key")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("app.Test() error = %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusUnauthorized)
	}
}

func TestRequireInternalAPIKey_ReturnsErrorWhenExpectedAPIKeyMissing(t *testing.T) {
	t.Parallel()

	handler, err := RequireInternalAPIKey(InternalAPIKeyConfig{})
	if !errors.Is(err, ErrMissingExpectedAPIKey) {
		t.Fatalf("error = %v, want %v", err, ErrMissingExpectedAPIKey)
	}
	if handler != nil {
		t.Fatalf("handler = %v, want nil", handler)
	}
}

func TestRequirePublicAuth_AllowsBearerToken(t *testing.T) {
	t.Parallel()

	validator := &validatorStub{}
	app := fiber.New()
	app.Use(mustPublicAuth(t, PublicAuthConfig{
		Validator: validator,
	}))
	app.Get("/", func(c fiber.Ctx) error { return c.SendString("ok") })

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer abc.def.ghi")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("app.Test() error = %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if validator.lastToken != "abc.def.ghi" {
		t.Fatalf("token = %q, want %q", validator.lastToken, "abc.def.ghi")
	}
}

func TestRequirePublicAuth_PassesBearerCallerInServiceContext(t *testing.T) {
	type requestKey struct{}
	want := Caller{ID: "operator-42", Name: "Operator", Email: "operator@example.com", UserRole: "admin"}
	validator := &validatorStub{
		validateTokenFn: func(ctx context.Context, token string) (Caller, error) {
			if token != "valid-token" || ctx.Value(requestKey{}) != "request-123" {
				return Caller{}, errors.New("unexpected validation input")
			}
			if _, ok := ctx.Deadline(); !ok {
				return Caller{}, errors.New("validation deadline is missing")
			}
			return want, nil
		},
	}
	app := fiber.New()
	app.Use(func(c fiber.Ctx) error {
		c.SetContext(context.WithValue(c.Context(), requestKey{}, "request-123"))
		return c.Next()
	})
	app.Use(mustPublicAuth(t, PublicAuthConfig{Validator: validator}))
	service := func(ctx context.Context) error {
		if _, ok := ctx.Deadline(); ok {
			return errors.New("service inherited the validation deadline")
		}
		if got, ok := CallerFromContext(ctx); !ok || got != want {
			return errors.New("service did not receive the authenticated caller")
		}
		if ctx.Value(requestKey{}) != "request-123" {
			return errors.New("existing request context was lost")
		}
		return nil
	}
	app.Get("/", func(c fiber.Ctx) error {
		if err := service(c.Context()); err != nil {
			return err
		}
		return c.SendStatus(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer valid-token")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, want 200: %s", resp.StatusCode, body)
	}
}

func TestRequirePublicAuth_BearerOnlySkipsAPIKeyValidation(t *testing.T) {
	for _, tt := range []struct {
		name       string
		bearer     string
		wantStatus int
	}{
		{name: "API key alone", wantStatus: http.StatusUnauthorized},
		{name: "bearer with API key", bearer: "Bearer valid-token", wantStatus: http.StatusOK},
	} {
		t.Run(tt.name, func(t *testing.T) {
			validator := &validatorStub{validateTokenFn: func(context.Context, string) (Caller, error) {
				return Caller{ID: "verified-user"}, nil
			}}
			app := fiber.New()
			app.Use(mustPublicAuth(t, PublicAuthConfig{Validator: validator, BearerOnly: true}))
			app.Get("/", func(c fiber.Ctx) error {
				caller, ok := CallerFromContext(c.Context())
				if !ok || caller.ID != "verified-user" {
					return errors.New("handler did not receive the bearer caller")
				}
				return c.SendStatus(http.StatusOK)
			})
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set("X-API-KEY", "valid-key")
			req.Header.Set("Authorization", tt.bearer)
			resp, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != tt.wantStatus || validator.lastAPIKey != "" {
				t.Fatalf("status = %d, API key attempted = %t", resp.StatusCode, validator.lastAPIKey != "")
			}
		})
	}
}

func TestRequirePublicAuth_AllowsAPIKey(t *testing.T) {
	t.Parallel()

	validator := &validatorStub{}
	app := fiber.New()
	app.Use(mustPublicAuth(t, PublicAuthConfig{
		Validator: validator,
	}))
	app.Get("/", func(c fiber.Ctx) error {
		if caller, ok := CallerFromContext(c.Context()); !ok || caller.ID != "test-user" {
			return errors.New("handler did not receive the API-key caller")
		}
		return c.SendString("ok")
	})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-API-KEY", "public-api-key")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("app.Test() error = %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if validator.lastAPIKey != "public-api-key" {
		t.Fatalf("api key = %q, want %q", validator.lastAPIKey, "public-api-key")
	}
}

func TestRequirePublicAuth_ClassifiesIdentityValidationFailures(t *testing.T) {
	rejected := apperror.New(apperror.CodeUnauthorized, "invalid API key")
	unavailable := apperror.New(apperror.CodeInternal, "OWSEC unavailable")
	timedOut := apperror.New(apperror.CodeTimeout, "validation timed out")
	for _, tt := range []struct {
		name            string
		apiKey          Caller
		apiKeyErr       error
		bearer          Caller
		bearerErr       error
		wantID          string
		wantStatus      int
		wantBearerCalls int32
	}{
		{
			name: "API key wins", apiKey: Caller{ID: "key-owner"}, bearer: Caller{ID: "token-owner"},
			wantID: "key-owner", wantStatus: http.StatusOK,
		},
		{
			name: "rejected key falls back to bearer", apiKeyErr: rejected, bearer: Caller{ID: "token-owner"},
			wantID: "token-owner", wantStatus: http.StatusOK, wantBearerCalls: 1,
		},
		{
			name: "both credentials rejected", apiKeyErr: rejected, bearerErr: rejected,
			wantStatus: http.StatusUnauthorized, wantBearerCalls: 1,
		},
		{
			name: "missing key identity stops validation", bearer: Caller{ID: "token-owner"},
			wantStatus: http.StatusBadGateway,
		},
		{
			name: "OWSEC outage stops validation", apiKeyErr: unavailable, bearer: Caller{ID: "token-owner"},
			wantStatus: http.StatusBadGateway,
		},
		{
			name: "unclassified error stops validation", apiKeyErr: errors.New("validation failed"),
			bearer: Caller{ID: "token-owner"}, wantStatus: http.StatusBadGateway,
		},
		{
			name: "API key timeout stops validation", apiKeyErr: timedOut, bearer: Caller{ID: "token-owner"},
			wantStatus: http.StatusGatewayTimeout,
		},
		{
			name:      "wrapped transport timeout stops validation",
			apiKeyErr: apperror.Wrap(apperror.CodeInternal, "OWSEC request failed", &net.DNSError{IsTimeout: true}),
			bearer:    Caller{ID: "token-owner"}, wantStatus: http.StatusGatewayTimeout,
		},
		{
			name: "bearer timeout after rejected key", apiKeyErr: rejected, bearerErr: context.DeadlineExceeded,
			wantStatus: http.StatusGatewayTimeout, wantBearerCalls: 1,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var bearerCalls, handlerCalls atomic.Int32
			validator := &validatorStub{
				validateTokenFn: func(_ context.Context, token string) (Caller, error) {
					bearerCalls.Add(1)
					if token != "valid-token" {
						return Caller{}, errors.New("unexpected bearer token")
					}
					return tt.bearer, tt.bearerErr
				},
				validateAPIKeyFn: func(_ context.Context, key string) (Caller, error) {
					if key != "valid-key" {
						return Caller{}, errors.New("unexpected API key")
					}
					return tt.apiKey, tt.apiKeyErr
				},
			}
			app := fiber.New()
			app.Use(mustPublicAuth(t, PublicAuthConfig{Validator: validator}))
			app.Get("/", func(c fiber.Ctx) error {
				handlerCalls.Add(1)
				caller, ok := CallerFromContext(c.Context())
				if !ok {
					return errors.New("handler did not receive a caller identity")
				}
				return c.SendString(caller.ID)
			})
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set("X-API-KEY", "valid-key")
			req.Header.Set("Authorization", "Bearer valid-token")
			resp, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != tt.wantStatus {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tt.wantStatus)
			}
			if got := bearerCalls.Load(); got != tt.wantBearerCalls {
				t.Fatalf("bearer validator calls = %d, want %d", got, tt.wantBearerCalls)
			}
			if tt.wantID != "" {
				body, _ := io.ReadAll(resp.Body)
				if string(body) != tt.wantID {
					t.Fatalf("caller ID = %q, want %q", body, tt.wantID)
				}
			} else if handlerCalls.Load() != 0 {
				t.Fatal("handler ran despite validation failure")
			}
		})
	}
}

func TestRequirePublicAuth_UsesAPIKeyWhenBothProvidedAndAPIKeySucceeds(t *testing.T) {
	t.Parallel()

	validator := &validatorStub{tokenErr: errors.New("token should not be used")}
	app := fiber.New()
	app.Use(mustPublicAuth(t, PublicAuthConfig{
		Validator: validator,
	}))
	app.Get("/", func(c fiber.Ctx) error { return c.SendString("ok") })

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-API-KEY", "good-key")
	req.Header.Set("Authorization", "Bearer bad-token")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("app.Test() error = %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if validator.lastToken != "" {
		t.Fatalf("token validator should not be used when API key succeeds, got %q", validator.lastToken)
	}
}

func TestRequirePublicAuth_FallsBackToBearerWhenAPIKeyFails(t *testing.T) {
	t.Parallel()

	validator := &validatorStub{apiKeyErr: apperror.New(apperror.CodeUnauthorized, "invalid api key")}
	app := fiber.New()
	app.Use(mustPublicAuth(t, PublicAuthConfig{
		Validator: validator,
	}))
	app.Get("/", func(c fiber.Ctx) error { return c.SendString("ok") })

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-API-KEY", "bad-key")
	req.Header.Set("Authorization", "Bearer good-token")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("app.Test() error = %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
}

func TestRequirePublicAuth_RejectsRawAuthorizationWithoutBearerPrefix(t *testing.T) {
	t.Parallel()

	validator := &validatorStub{}
	app := fiber.New()
	app.Use(mustPublicAuth(t, PublicAuthConfig{
		Validator: validator,
	}))
	app.Get("/", func(c fiber.Ctx) error { return c.SendString("ok") })

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "raw-token")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("app.Test() error = %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusUnauthorized)
	}
}

func TestRequirePublicAuth_RejectsWhenNoCredentialsProvided(t *testing.T) {
	t.Parallel()

	app := fiber.New()
	app.Use(mustPublicAuth(t, PublicAuthConfig{
		Validator: &validatorStub{},
	}))
	app.Get("/", func(c fiber.Ctx) error { return c.SendString("ok") })

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("app.Test() error = %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusUnauthorized)
	}
}

func TestRequirePublicAuth_RejectsWhenBothCredentialsFail(t *testing.T) {
	t.Parallel()

	validator := &validatorStub{
		apiKeyErr: apperror.New(apperror.CodeUnauthorized, "invalid api key"),
		tokenErr:  apperror.New(apperror.CodeUnauthorized, "invalid token"),
	}
	app := fiber.New()
	app.Use(mustPublicAuth(t, PublicAuthConfig{
		Validator: validator,
	}))
	app.Get("/", func(c fiber.Ctx) error { return c.SendString("ok") })

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-API-KEY", "bad-key")
	req.Header.Set("Authorization", "Bearer bad-token")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("app.Test() error = %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusUnauthorized)
	}
}

func TestRequirePublicAuth_UsesValidationErrorMapper(t *testing.T) {
	t.Parallel()

	validator := &validatorStub{
		apiKeyErr: apperror.New(apperror.CodeUnauthorized, "invalid api key"),
		tokenErr:  apperror.New(apperror.CodeUnauthorized, "expired token"),
	}
	app := fiber.New()
	app.Use(mustPublicAuth(t, PublicAuthConfig{
		Validator: validator,
		OnValidationError: func(c fiber.Ctx, err error) error {
			return c.Status(http.StatusForbidden).SendString(err.Error())
		},
	}))
	app.Get("/", func(c fiber.Ctx) error { return c.SendString("ok") })

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-API-KEY", "bad-key")
	req.Header.Set("Authorization", "Bearer bad-token")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("app.Test() error = %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusForbidden)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "invalid api key") || !strings.Contains(string(body), "expired token") {
		t.Fatalf("expected combined errors in body, got %q", string(body))
	}
}

func TestRequirePublicAuth_ReturnsErrorWhenValidatorMissing(t *testing.T) {
	t.Parallel()

	handler, err := RequirePublicAuth(PublicAuthConfig{})
	if !errors.Is(err, ErrMissingValidator) {
		t.Fatalf("error = %v, want %v", err, ErrMissingValidator)
	}
	if handler != nil {
		t.Fatalf("handler = %v, want nil", handler)
	}
}

func TestRequireInternalAPIKey_UsesCustomHeaderNames(t *testing.T) {
	t.Parallel()

	app := fiber.New()
	app.Use(mustInternalAuth(t, InternalAPIKeyConfig{
		InternalNameHeader: "X-SERVICE-NAME",
		APIKeyHeader:       "X-SVC-KEY",
		ExpectedAPIKey:     "secret-key",
	}))
	app.Get("/", func(c fiber.Ctx) error { return c.SendString("ok") })

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-SERVICE-NAME", "svc-a")
	req.Header.Set("X-SVC-KEY", "secret-key")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("app.Test() error = %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
}

func TestRequirePublicAuth_UsesCustomAuthorizationHeaderAndBearerPrefix(t *testing.T) {
	t.Parallel()

	validator := &validatorStub{}
	app := fiber.New()
	app.Use(mustPublicAuth(t, PublicAuthConfig{
		AuthorizationHeader: "X-AUTH",
		BearerPrefix:        "Token ",
		Validator:           validator,
	}))
	app.Get("/", func(c fiber.Ctx) error { return c.SendString("ok") })

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-AUTH", "Token abc.def.ghi")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("app.Test() error = %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if validator.lastToken != "abc.def.ghi" {
		t.Fatalf("token = %q, want %q", validator.lastToken, "abc.def.ghi")
	}
}

func TestRequirePublicAuth_UsesCustomAPIKeyHeader(t *testing.T) {
	t.Parallel()

	validator := &validatorStub{}
	app := fiber.New()
	app.Use(mustPublicAuth(t, PublicAuthConfig{
		APIKeyHeader: "X-PUBLIC-KEY",
		Validator:    validator,
	}))
	app.Get("/", func(c fiber.Ctx) error { return c.SendString("ok") })

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-PUBLIC-KEY", "public-api-key")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("app.Test() error = %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if validator.lastAPIKey != "public-api-key" {
		t.Fatalf("api key = %q, want %q", validator.lastAPIKey, "public-api-key")
	}
}

func TestRequirePublicAuth_ValidationTimeoutCancelsValidationCall(t *testing.T) {
	t.Parallel()

	validator := &validatorStub{
		validateAPIKeyFn: func(ctx context.Context, _ string) (Caller, error) {
			<-ctx.Done()
			return Caller{}, errors.New("transport stopped")
		},
	}
	app := fiber.New()
	app.Use(mustPublicAuth(t, PublicAuthConfig{
		APIKeyHeader:      "X-API-KEY",
		ValidationTimeout: 20 * time.Millisecond,
		Validator:         validator,
		OnValidationError: func(c fiber.Ctx, err error) error { return c.Status(http.StatusGatewayTimeout).SendString(err.Error()) },
	}))
	app.Get("/", func(c fiber.Ctx) error { return c.SendString("ok") })

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-API-KEY", "slow-key")
	req.Header.Set("Authorization", "Bearer valid-token")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("app.Test() error = %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusGatewayTimeout {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusGatewayTimeout)
	}
	if validator.lastToken != "" {
		t.Fatal("bearer validation ran after the API-key deadline")
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), context.DeadlineExceeded.Error()) {
		t.Fatalf("expected deadline exceeded in body, got %q", string(body))
	}
}
