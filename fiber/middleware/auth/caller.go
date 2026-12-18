// SPDX-License-Identifier: AGPL-3.0 OR LicenseRef-Commercial
// Copyright (c) 2025 Infernet Systems Pvt Ltd
// Portions copyright (c) Telecom Infra Project (TIP), BSD-3-Clause

package auth

import "context"

// Caller is the user account authenticated for a public request.
type Caller struct {
	ID          string
	Name        string
	Email       string
	UserRole    string
	Owner       string
	Suspended   bool
	BlackListed bool
}

// PublicTokenIdentityValidator is an optional capability of PublicAuthValidator.
type PublicTokenIdentityValidator interface {
	ValidateTokenWithIdentity(ctx context.Context, token string) (Caller, error)
}

// PublicAPIKeyIdentityValidator is an optional capability of PublicAuthValidator.
type PublicAPIKeyIdentityValidator interface {
	ValidateAPIKeyWithIdentity(ctx context.Context, apiKey string) (Caller, error)
}

type callerContextKey struct{}

// CallerFromContext retrieves the authenticated user attached by RequirePublicAuth.
// Fiber handlers should pass c.Context().
func CallerFromContext(ctx context.Context) (Caller, bool) {
	if ctx == nil {
		return Caller{}, false
	}
	caller, ok := ctx.Value(callerContextKey{}).(Caller)
	return caller, ok
}
