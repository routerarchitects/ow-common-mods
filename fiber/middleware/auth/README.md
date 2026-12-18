<!--
SPDX-License-Identifier: AGPL-3.0 OR LicenseRef-Commercial
Copyright (c) 2025 Infernet Systems Pvt Ltd
Portions copyright (c) Telecom Infra Project (TIP), BSD-3-Clause
-->

# Auth Middleware (`fiber/middleware/auth`)

This package provides reusable Fiber middlewares for:

- Internal/private API key authentication
- Public auth with either bearer token or API key authentication

## Usage

Import this package in code:

```go
import "github.com/routerarchitects/ow-common-mods/fiber/middleware/auth"
```

## Internal Auth (`RequireInternalAPIKey`)

Use this middleware for service-to-service/private endpoints.

### Validation Flow

1. Reads internal caller header (`X-INTERNAL-NAME` must be non empty, provides caller metadata only. It is not used in auth)
2. Reads API key header (`X-API-KEY` by default for authentication)
3. Compares with configured `ExpectedAPIKey` (constant-time comparison)

If any step fails, request is rejected with `401` (or custom `OnUnauthorized` handler).

### Config

- `InternalNameHeader` (default: `X-INTERNAL-NAME` for caller metadata)
- `APIKeyHeader` (default: `X-API-KEY`)
- `ExpectedAPIKey` (**required**)
- `OnUnauthorized` (optional custom unauthorized writer)

### Example

```go
internalAuth, err := auth.RequireInternalAPIKey(auth.InternalAPIKeyConfig{
    ExpectedAPIKey: os.Getenv("TOPOLOGY_PRIVATE_API_KEY"),
})
if err != nil {
    return err
}

app.Use(internalAuth)
```

## Public Auth (`RequirePublicAuth`)

Use this middleware for public endpoints with dynamic credential handling:

1. If `X-API-KEY` is present, API-key validation is attempted first.
2. If API-key validation succeeds, request is allowed immediately and bearer validation is skipped.
3. If the API key is rejected and `Authorization: Bearer <token>` is present, the middleware tries the bearer token.
4. If validation encounters an internal failure or times out, the request ends immediately.

### Validation Flow

1. Reads API key header (`X-API-KEY` by default)
2. Reads authorization header (`Authorization` by default)
3. Validates credentials against:
   - `Validator.ValidateAPIKey(ctx, apiKey)`
   - `Validator.ValidateToken(ctx, token)`

By default, rejected or missing credentials return `401`, validator failures such as an unavailable OWSEC service or missing caller ID return `502`, and validation timeouts return `504`. `OnValidationError` can customize the response for a validator error. `OnUnauthorized` can customize the default credential rejection response.

Validators can report a credential rejection with `apperror.CodeUnauthorized` or `apperror.CodeForbidden`, or a Fiber `401` or `403` error. Existing status-only validators can also continue returning plain errors for rejected credentials. Identity-aware validators should use an explicit rejection error so the middleware can distinguish it from an internal failure.

### Config

- `AuthorizationHeader` (default: `Authorization`)
- `BearerPrefix` (default: `Bearer `)
- `APIKeyHeader` (default: `X-API-KEY`)
- `ValidationTimeout` (default: `5s` per validator call)
- `Validator` (**required**)
- `OnUnauthorized` (optional custom unauthorized writer)
- `OnValidationError` (optional custom validator error mapper)

### Example

```go
type authServiceValidator struct {
    client AuthRPCClient
}

func (v authServiceValidator) ValidateToken(ctx context.Context, token string) error {
    return v.client.ValidateToken(ctx, token)
}

func (v authServiceValidator) ValidateAPIKey(ctx context.Context, apiKey string) error {
    return v.client.ValidateAPIKey(ctx, apiKey)
}

publicAuth, err := auth.RequirePublicAuth(auth.PublicAuthConfig{
    ValidationTimeout: 3 * time.Second,
    Validator: authServiceValidator{client: authClient},
})
if err != nil {
    return err
}

app.Use(publicAuth)
```

### Authenticated caller

A validator can implement `PublicTokenIdentityValidator`, `PublicAPIKeyIdentityValidator`, or both. The middleware calls the identity method for the corresponding credential when available. It requires a caller ID on success and adds the caller to the request context before running the next handler. Validators that implement only `PublicAuthValidator` still authenticate requests and return no caller identity.

To use OWSEC, adapt the `SecurityClient` result to `auth.Caller` and set `PublicAuthConfig.Validator` to `owsecValidator{SecurityClient: securityClient}`.

```go
type owsecValidator struct {
    *owsec.SecurityClient
}

func (v owsecValidator) ValidateTokenWithIdentity(ctx context.Context, token string) (auth.Caller, error) {
    result, err := v.SecurityClient.ValidateTokenWithIdentity(ctx, token)
    if err != nil {
        return auth.Caller{}, err
    }
    return toCaller(result.UserInfo), nil
}

func (v owsecValidator) ValidateAPIKeyWithIdentity(ctx context.Context, key string) (auth.Caller, error) {
    result, err := v.SecurityClient.ValidateAPIKeyWithIdentity(ctx, key)
    if err != nil {
        return auth.Caller{}, err
    }
    return toCaller(result.UserInfo), nil
}

func toCaller(user owsec.UserInfo) auth.Caller {
    return auth.Caller{
        ID:          user.ID,
        Name:        user.Name,
        Email:       user.Email,
        UserRole:    user.UserRole,
        Owner:       user.Owner,
        Suspended:   user.Suspended,
        BlackListed: user.BlackListed,
    }
}
```

Fiber handlers read the user with `auth.CallerFromContext(c.Context())`. Service methods receiving `c.Context()` can read it with `auth.CallerFromContext(ctx)`. Operations that require a user for audit or idempotency should handle a `false` result before performing a write. Private internal-key authentication provides no user identity.

A bearer-only validator wrapper should forward the token identity method when its underlying validator supports it. Only expose the identity capabilities for credential types the wrapper accepts.

## Important Notes

- `RequireInternalAPIKey` returns an error if `ExpectedAPIKey` is empty.
- `RequirePublicAuth` returns an error if `Validator` is nil.
- Validator methods receive a timeout-bound context derived from `fiber.Ctx.Context()`.
- Raw `Authorization: <token>` is rejected; bearer auth requires `Authorization: Bearer <token>`.
