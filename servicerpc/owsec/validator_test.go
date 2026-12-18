// SPDX-License-Identifier: AGPL-3.0 OR LicenseRef-Commercial
// Copyright (c) 2025 Infernet Systems Pvt Ltd
// Portions copyright (c) Telecom Infra Project (TIP), BSD-3-Clause

package owsec

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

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

func TestValidateToken_Success(t *testing.T) {
	client, err := newSecurityClient(t, &scriptedRequester{
		calls: []reqCall{
			{matchURL: "/validateToken", resp: &mockResponse{status: 200}},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if err := client.ValidateToken(context.Background(), "abc"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestValidateTokenWithIdentityReturnsUserInfo(t *testing.T) {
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

	result, err := client.ValidateTokenWithIdentity(context.Background(), "abc")
	if err != nil {
		t.Fatal(err)
	}
	want := UserInfo{
		ID: "user-42", Name: "Operator", Email: "operator@example.com", UserRole: "admin", Owner: "org-5",
	}
	if result == nil || result.UserInfo != want {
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
		validate func(*SecurityClient, context.Context, string) (*AuthIdentity, error)
	}{
		{name: "bearer", validate: (*SecurityClient).ValidateTokenWithIdentity},
		{name: "api key", validate: (*SecurityClient).ValidateAPIKeyWithIdentity},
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
				if identity != nil || apperror.CodeOf(err) != apperror.CodeInternal {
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

	err = client.ValidateToken(context.Background(), "   ")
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

	err = client.ValidateToken(context.Background(), "abc")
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

	err = client.ValidateToken(context.Background(), "abc")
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

	err = client.ValidateToken(context.Background(), "abc")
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

	err = client.ValidateToken(context.Background(), "abc")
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

	err = client.ValidateToken(context.Background(), "abc")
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

func TestValidateAPIKey_Success(t *testing.T) {
	client, err := newSecurityClient(t, &scriptedRequester{
		calls: []reqCall{
			{matchURL: "/validateApiKey?apikey=abc", resp: &mockResponse{status: 200}},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if err = client.ValidateAPIKey(context.Background(), "abc"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestValidateAPIKeyWithIdentityReturnsKeyOwner(t *testing.T) {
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

	result, err := client.ValidateAPIKeyWithIdentity(context.Background(), " key+part&scope ")
	if err != nil {
		t.Fatal(err)
	}
	want := UserInfo{ID: "key-owner-42", Email: "owner@example.com", BlackListed: true}
	if result == nil || result.UserInfo != want {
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

	err = client.ValidateAPIKey(context.Background(), "   ")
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

	err = client.ValidateAPIKey(context.Background(), "abc")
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

	err = client.ValidateAPIKey(context.Background(), "abc")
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
	err = client.ValidateAPIKey(context.Background(), "abc")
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

	err = client.ValidateAPIKey(context.Background(), "abc")
	if err == nil {
		t.Fatalf("expected error")
	}
	if got := apperror.CodeOf(err); got != apperror.CodeUnauthorized {
		t.Fatalf("expected unauthorized, got %s", got)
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

	err = client.ValidateAPIKey(context.Background(), "abc")
	if err == nil {
		t.Fatalf("expected error")
	}
	if got := apperror.CodeOf(err); got != apperror.CodeInternal {
		t.Fatalf("expected internal, got %s", got)
	}
}
