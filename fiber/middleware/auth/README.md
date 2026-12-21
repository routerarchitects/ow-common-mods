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

Public authentication uses one `PublicAuthValidator`. Both validation methods return an authenticated `auth.Caller` with a nonempty ID.

1. If `X-API-KEY` is present, API-key validation is attempted first.
2. If API-key validation succeeds, request is allowed immediately and bearer validation is skipped.
3. If the API key is rejected and `Authorization: Bearer <token>` is present, the middleware tries the bearer token.
4. If validation encounters an internal failure or times out, the request ends immediately.

Set `BearerOnly: true` for routes that require a bearer token. The middleware skips API-key validation on those routes.

By default, rejected or missing credentials return `401`, validator failures such as an unavailable OWSEC service or missing caller ID return `502`, and validation timeouts return `504`. `OnValidationError` can customize the response for a validator error. `OnUnauthorized` can customize the default credential rejection response.

Validators report a credential rejection with `apperror.CodeUnauthorized` or `apperror.CodeForbidden`, or a Fiber `401` or `403` error. Other errors indicate a validation failure.

### Config

- `AuthorizationHeader` (default: `Authorization`)
- `BearerPrefix` (default: `Bearer `)
- `APIKeyHeader` (default: `X-API-KEY`)
- `BearerOnly` (default: `false`)
- `ValidationTimeout` (default: `5s` per validator call)
- `Validator` (**required**)
- `OnUnauthorized` (optional custom unauthorized writer)
- `OnValidationError` (optional custom validator error mapper)

### OWSEC integration

Pass `*owsec.SecurityClient` directly as the validator.

```go
publicAuth, err := auth.RequirePublicAuth(auth.PublicAuthConfig{
    Validator:         securityClient,
    ValidationTimeout: 3 * time.Second,
})
if err != nil {
    return err
}

app.Use(publicAuth)
```

### Authenticated caller

Fiber handlers read the user with `auth.CallerFromContext(c.Context())`. Pass `c.Context()` to service methods so they can read it with `auth.CallerFromContext(ctx)`. Use the verified ID for audit fields and per-user idempotency.

### Upgrading from v0.1.x

Upgrade the authentication middleware and ServiceRPC together. Custom validators must return `(auth.Caller, error)` from `ValidateToken` and `ValidateAPIKey`, with a verified ID on success. Applications that wrapped the validator for bearer-only routes can pass the same validator with `BearerOnly: true`.

## Important Notes

- `RequireInternalAPIKey` returns an error if `ExpectedAPIKey` is empty.
- `RequirePublicAuth` returns an error if `Validator` is nil.
- Validator methods receive a timeout-bound context derived from `fiber.Ctx.Context()`.
- Raw `Authorization: <token>` is rejected; bearer auth requires `Authorization: Bearer <token>`.
- `CallerFromContext` returns `(Caller{}, false)` when `ctx` is `nil` or no authenticated caller is attached.
