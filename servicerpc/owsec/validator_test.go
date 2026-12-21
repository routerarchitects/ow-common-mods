// SPDX-License-Identifier: AGPL-3.0 OR LicenseRef-Commercial
// Copyright (c) 2025 Infernet Systems Pvt Ltd
// Portions copyright (c) Telecom Infra Project (TIP), BSD-3-Clause

package owsec

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/routerarchitects/ow-common-mods/fiber/middleware/auth"
	"github.com/routerarchitects/ow-common-mods/servicerpc/common"
	"github.com/routerarchitects/ra-common-mods/apperror"
)

type mockResolver struct {
	instance *common.ServiceInstance
}

func (m *mockResolver) Resolve(serviceName string) (*common.ServiceInstance, error) {
	return m.instance, nil
}

type mockResponse struct {
	status int
	body   []byte
}

func (m *mockResponse) StatusCode() int { return m.status }
func (m *mockResponse) Body() []byte    { return m.body }
func (m *mockResponse) Close()          {}

type scriptedRequester struct {
	callIdx int
	calls   []reqCall
}

type reqCall struct {
	matchURL string
	resp     common.Response
	err      error
}

func (s *scriptedRequester) Send(ctx context.Context, method, url string, headers map[string]string, body []byte) (common.Response, error) {
	if s.callIdx >= len(s.calls) {
		return nil, errors.New("unexpected call")
	}
	cur := s.calls[s.callIdx]
	s.callIdx++
	if cur.matchURL != "" && !strings.Contains(url, cur.matchURL) {
		return nil, errors.New("unexpected url: " + url)
	}
	return cur.resp, cur.err
}

func newSecurityClient(t *testing.T, requester common.Requester) (*SecurityClient, error) {
	t.Helper()
	base, err := common.NewServiceRPCBaseWithDeps(
		&mockResolver{instance: &common.ServiceInstance{Key: "k", PrivateEndPoint: "http://owsec.local"}},
		requester,
		"caller",
		slog.Default(),
	)
	if err != nil {
		t.Fatalf("unexpected deps error: %v", err)
	}
	return NewSecurityClient(base)
}

func TestSecurityClientAuthenticatesThroughPublicMiddleware(t *testing.T) {
	const userID = "owsec-user"
	for _, tt := range []struct {
		name         string
		keyStatus    int
		bearerStatus int
		wantStatus   int
		wantCalls    int
	}{
		{name: "API key caller", keyStatus: 200, wantStatus: 200, wantCalls: 1},
		{name: "bearer caller", bearerStatus: 200, wantStatus: 200, wantCalls: 1},
		{name: "key rejection permits bearer", keyStatus: 401, bearerStatus: 200, wantStatus: 200, wantCalls: 2},
		{name: "key route missing prevents bearer", keyStatus: 404, bearerStatus: 200, wantStatus: 502, wantCalls: 1},
		{name: "bearer not found is rejected", bearerStatus: 404, wantStatus: 401, wantCalls: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			transport := &scriptedRequester{}
			identity := []byte(`{"userInfo":{"id":"` + userID + `"}}`)
			if tt.keyStatus != 0 {
				req.Header.Set("X-API-KEY", "sample-key")
				transport.calls = append(transport.calls, reqCall{
					matchURL: "/validateApiKey?apikey=sample-key",
					resp:     &mockResponse{status: tt.keyStatus, body: identity},
				})
			}
			if tt.bearerStatus != 0 {
				req.Header.Set("Authorization", "Bearer sample-token")
				transport.calls = append(transport.calls, reqCall{
					matchURL: "/validateToken?token=sample-token",
					resp:     &mockResponse{status: tt.bearerStatus, body: identity},
				})
			}
			client, err := newSecurityClient(t, transport)
			if err != nil {
				t.Fatal(err)
			}
			middleware, err := auth.RequirePublicAuth(auth.PublicAuthConfig{Validator: client})
			if err != nil {
				t.Fatal(err)
			}
			var handlerCalled bool
			app := fiber.New()
			app.Use(middleware)
			app.Get("/", func(c fiber.Ctx) error {
				handlerCalled = true
				caller, ok := auth.CallerFromContext(c.Context())
				if !ok {
					return errors.New("handler did not receive an authenticated caller")
				}
				return c.SendString(caller.ID)
			})
			resp, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != tt.wantStatus || transport.callIdx != tt.wantCalls {
				t.Fatalf("status = %d, validation calls = %d, want %d and %d", resp.StatusCode, transport.callIdx, tt.wantStatus, tt.wantCalls)
			}
			if tt.wantStatus == http.StatusOK {
				body, err := io.ReadAll(resp.Body)
				if err != nil || string(body) != userID {
					t.Fatalf("caller ID = %q, error = %v, want %q", body, err, userID)
				}
			} else if handlerCalled {
				t.Fatal("handler ran after validation failed")
			}
		})
	}
}

func TestValidateTokenReturnsUserInfo(t *testing.T) {
	client, err := newSecurityClient(t, &scriptedRequester{
		calls: []reqCall{{
			matchURL: "/validateToken?token=abc",
			resp: &mockResponse{status: 200, body: []byte(`{
				"userInfo":{"id":"user-42","name":"Operator","email":"operator@example.com",
				"userRole":"admin","owner":"org-5","suspended":false,"blackListed":false},
				"tokenInfo":{"access_token":"ignored"}
			}`)},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	result, err := client.ValidateToken(context.Background(), "abc")
	if err != nil {
		t.Fatal(err)
	}
	want := auth.Caller{
		ID: "user-42", Name: "Operator", Email: "operator@example.com", UserRole: "admin", Owner: "org-5",
	}
	if result != want {
		t.Fatalf("identity = %+v, want user %+v", result, want)
	}
}

func TestIdentityValidationRejectsIncompleteOWSECResponses(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "empty body"},
		{name: "malformed JSON", body: `{"userInfo":`},
		{name: "missing user", body: `{"tokenInfo":{}}`},
		{name: "missing ID", body: `{"userInfo":{"email":"operator@example.com"}}`},
		{name: "blank ID", body: `{"userInfo":{"id":" "}}`},
		{name: "wrong ID type", body: `{"userInfo":{"id":42}}`},
	}
	for _, credential := range []struct {
		name     string
		validate func(*SecurityClient, context.Context, string) (auth.Caller, error)
	}{
		{name: "bearer", validate: (*SecurityClient).ValidateToken},
		{name: "api key", validate: (*SecurityClient).ValidateAPIKey},
	} {
		for _, tt := range tests {
			t.Run(credential.name+"/"+tt.name, func(t *testing.T) {
				client, err := newSecurityClient(t, &scriptedRequester{
					calls: []reqCall{{resp: &mockResponse{status: 200, body: []byte(tt.body)}}},
				})
				if err != nil {
					t.Fatal(err)
				}
				identity, err := credential.validate(client, context.Background(), "valid-credential")
				if identity != (auth.Caller{}) || apperror.CodeOf(err) != apperror.CodeInternal {
					t.Fatalf("identity = %+v, error = %v, want internal error with no identity", identity, err)
				}
			})
		}
	}
}

func TestValidateToken_EmptyTokenReturnsUnauthorized(t *testing.T) {
	req := &scriptedRequester{
		calls: []reqCall{},
	}
	client, err := newSecurityClient(t, req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	_, err = client.ValidateToken(context.Background(), "   ")
	if err == nil {
		t.Fatalf("expected error")
	}
	if got := apperror.CodeOf(err); got != apperror.CodeUnauthorized {
		t.Fatalf("expected unauthorized, got %s", got)
	}
	if req.callIdx != 0 {
		t.Fatalf("expected no endpoint call, call count=%d", req.callIdx)
	}
}

func TestValidateToken_TransportFailure(t *testing.T) {
	client, err := newSecurityClient(t, &scriptedRequester{
		calls: []reqCall{
			{matchURL: "/validateToken", err: errors.New("connection refused")},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	_, err = client.ValidateToken(context.Background(), "abc")
	if err == nil {
		t.Fatalf("expected error")
	}
	if apperror.CodeOf(err) != apperror.CodeInternal {
		t.Fatalf("expected internal, got %s", apperror.CodeOf(err))
	}
}

func TestValidateToken_RejectStatusReturnsUnauthorized(t *testing.T) {
	client, err := newSecurityClient(t, &scriptedRequester{
		calls: []reqCall{
			{matchURL: "/validateToken", resp: &mockResponse{status: 401}},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	_, err = client.ValidateToken(context.Background(), "abc")
	if err == nil {
		t.Fatalf("expected error")
	}
	if apperror.CodeOf(err) != apperror.CodeUnauthorized {
		t.Fatalf("expected unauthorized, got %s", apperror.CodeOf(err))
	}
}

func TestValidateToken_UnexpectedStatusReturnsInternal(t *testing.T) {
	client, err := newSecurityClient(t, &scriptedRequester{
		calls: []reqCall{
			{matchURL: "/validateToken", resp: &mockResponse{status: 500}},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	_, err = client.ValidateToken(context.Background(), "abc")
	if err == nil {
		t.Fatalf("expected error")
	}
	if got := apperror.CodeOf(err); got != apperror.CodeInternal {
		t.Fatalf("expected internal, got %s", got)
	}
}

func TestValidateToken_ContextCanceledReturnsTimeout(t *testing.T) {
	req := &scriptedRequester{
		calls: []reqCall{
			{matchURL: "/validateToken", err: context.Canceled},
		},
	}
	client, err := newSecurityClient(t, req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	_, err = client.ValidateToken(context.Background(), "abc")
	if err == nil {
		t.Fatalf("expected error")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context canceled error, got %v", err)
	}
	if got := apperror.CodeOf(err); got != apperror.CodeTimeout {
		t.Fatalf("expected timeout code, got %s", got)
	}
	if req.callIdx != 1 {
		t.Fatalf("expected single endpoint call, call count=%d", req.callIdx)
	}
}

func TestValidateToken_DeadlineExceededReturnsTimeout(t *testing.T) {
	req := &scriptedRequester{
		calls: []reqCall{
			{matchURL: "/validateToken", err: context.DeadlineExceeded},
		},
	}
	client, err := newSecurityClient(t, req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	_, err = client.ValidateToken(context.Background(), "abc")
	if err == nil {
		t.Fatalf("expected error")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline exceeded error, got %v", err)
	}
	if got := apperror.CodeOf(err); got != apperror.CodeTimeout {
		t.Fatalf("expected timeout code, got %s", got)
	}
	if req.callIdx != 1 {
		t.Fatalf("expected single endpoint call, call count=%d", req.callIdx)
	}
}

func TestValidateAPIKeyReturnsKeyOwner(t *testing.T) {
	client, err := newSecurityClient(t, &scriptedRequester{
		calls: []reqCall{{
			matchURL: "/validateApiKey?apikey=key%2Bpart%26scope",
			resp: &mockResponse{status: 200, body: []byte(`{
				"userInfo":{"id":"key-owner-42","email":"owner@example.com","blackListed":true},
				"tokenInfo":{},"expiresOn":1797000000
			}`)},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	result, err := client.ValidateAPIKey(context.Background(), " key+part&scope ")
	if err != nil {
		t.Fatal(err)
	}
	want := auth.Caller{ID: "key-owner-42", Email: "owner@example.com", BlackListed: true}
	if result != want {
		t.Fatalf("identity = %+v, want user %+v", result, want)
	}
}

func TestValidateAPIKey_EmptyAPIKeyReturnsUnauthorized(t *testing.T) {
	req := &scriptedRequester{
		calls: []reqCall{
			{matchURL: "/validateApiKey", resp: &mockResponse{status: 200}},
		},
	}
	client, err := newSecurityClient(t, req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	_, err = client.ValidateAPIKey(context.Background(), "   ")
	if err == nil {
		t.Fatalf("expected error")
	}
	if got := apperror.CodeOf(err); got != apperror.CodeUnauthorized {
		t.Fatalf("expected unauthorized, got %s", got)
	}
	if req.callIdx != 0 {
		t.Fatalf("expected no endpoint call, call count=%d", req.callIdx)
	}
}

func TestValidateAPIKey_ContextCanceledReturnsTimeout(t *testing.T) {
	req := &scriptedRequester{
		calls: []reqCall{
			{matchURL: "/validateApiKey", err: context.Canceled},
		},
	}
	client, err := newSecurityClient(t, req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	_, err = client.ValidateAPIKey(context.Background(), "abc")
	if err == nil {
		t.Fatalf("expected error")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context canceled error, got %v", err)
	}
	if got := apperror.CodeOf(err); got != apperror.CodeTimeout {
		t.Fatalf("expected timeout code, got %s", got)
	}
}

func TestValidateAPIKey_GenericTransportFailureIsPreserved(t *testing.T) {
	transportErr := errors.New("connection refused")
	req := &scriptedRequester{
		calls: []reqCall{
			{matchURL: "/validateApiKey", err: transportErr},
		},
	}
	client, err := newSecurityClient(t, req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	_, err = client.ValidateAPIKey(context.Background(), "abc")
	if err == nil {
		t.Fatalf("expected error")
	}
	if !errors.Is(err, transportErr) {
		t.Fatalf("expected transport error to be preserved, got %v", err)
	}
	if got := apperror.CodeOf(err); got != apperror.CodeInternal {
		t.Fatalf("expected internal code, got %s", got)
	}
}

func TestValidateAPIKey_DeadlineExceededReturnsTimeout(t *testing.T) {
	req := &scriptedRequester{
		calls: []reqCall{
			{matchURL: "/validateApiKey", err: context.DeadlineExceeded},
		},
	}
	client, err := newSecurityClient(t, req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	_, err = client.ValidateAPIKey(context.Background(), "abc")
	if err == nil {
		t.Fatalf("expected error")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline exceeded error, got %v", err)
	}
	if got := apperror.CodeOf(err); got != apperror.CodeTimeout {
		t.Fatalf("expected timeout code, got %s", got)
	}
}

func TestValidateAPIKey_RejectStatusReturnsUnauthorized(t *testing.T) {
	client, err := newSecurityClient(t, &scriptedRequester{
		calls: []reqCall{
			{matchURL: "/validateApiKey", resp: &mockResponse{status: 401}},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	_, err = client.ValidateAPIKey(context.Background(), "abc")
	if err == nil {
		t.Fatalf("expected error")
	}
	if got := apperror.CodeOf(err); got != apperror.CodeUnauthorized {
		t.Fatalf("expected unauthorized, got %s", got)
	}
}

func TestValidateAPIKeyNotFoundReturnsInternalError(t *testing.T) {
	client, err := newSecurityClient(t, &scriptedRequester{
		calls: []reqCall{{matchURL: "/validateApiKey?apikey=abc", resp: &mockResponse{status: 404}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	identity, err := client.ValidateAPIKey(context.Background(), "abc")
	if identity != (auth.Caller{}) || apperror.CodeOf(err) != apperror.CodeInternal {
		t.Fatalf("identity = %+v, error = %v, want internal error with no identity", identity, err)
	}
}

func TestValidateAPIKey_UnexpectedStatusReturnsInternal(t *testing.T) {
	client, err := newSecurityClient(t, &scriptedRequester{
		calls: []reqCall{
			{matchURL: "/validateApiKey", resp: &mockResponse{status: 500}},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	_, err = client.ValidateAPIKey(context.Background(), "abc")
	if err == nil {
		t.Fatalf("expected error")
	}
	if got := apperror.CodeOf(err); got != apperror.CodeInternal {
		t.Fatalf("expected internal, got %s", got)
	}
}
