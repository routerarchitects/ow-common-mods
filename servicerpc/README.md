<!--
SPDX-License-Identifier: AGPL-3.0 OR LicenseRef-Commercial
Copyright (c) 2025 Infernet Systems Pvt Ltd
Portions copyright (c) Telecom Infra Project (TIP), BSD-3-Clause
-->

# servicerpc

`servicerpc` provides service-to-service clients built on:
- service discovery (`servicediscovery`)
- a pluggable HTTP requester abstraction
- shared application errors (`apperrors`)

The module currently exposes:
- `AnalyticsClient` for `owanalytics`
- `SecurityClient` for `owsec`
- `ProvisioningClient` for `owprov`

## Core Design

- Interface-based dependency injection for transport boundaries:
  - `common.ServiceResolver`
  - `common.Requester`
  - `common.Response`
- Default production wiring:
  - discovery-backed resolver via `common.NewDiscoveryResolver(...)`
  - Fiber HTTP requester via `common.NewFiberRequester(...)`
- Errors are returned (no panics) using `apperrors`.

## Timeout Contract (Important)

This module **does not apply an internal request timeout**.

Caller context is the single source of cancellation and timeout behavior.
Always pass a context with deadline/timeout (for example `context.WithTimeout`).

If `ctx` is `nil`, APIs return `apperrors.CodeInvalidInput`.

## Quick Start

```go
ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
defer cancel()

rpc, err := servicerpc.NewServiceRpc(discovery, servicerpc.ServiceRpcConfig{
    TLSRootCA:    "/etc/ssl/custom-root-ca.pem", // optional
    InternalName: "owmyservice",                 // required
}, logger)
if err != nil {
    return err
}

timepoints, err := rpc.AnalyticsClient().GetTimepoints(ctx, analytics.TimepointRequest{
    BoardID:    "board-1",
    FromDate:   1710000000,
    EndDate:    1710003600,
    MaxRecords: 500,
})
if err != nil {
    return err
}
_ = timepoints
```

## API Summary

### Top-level package (`servicerpc`)
- `NewServiceRpc(discovery, cfg, logger) (*ServiceRpc, error)`
- `(*ServiceRpc).AnalyticsClient()`
- `(*ServiceRpc).SecurityClient()`
- `(*ServiceRpc).ProvisioningClient()`

### Provisioning (`servicerpc/owprov`)

`CountInventory`, `ListInventory`, `GetInventory`, `GetVenue`, and `GetEntity` use the discovered OWPROV private HTTPS endpoint. Use an OWPROV build that includes the private authentication and `SYSTEM` inventory fix (`142d763`).

```go
client, err := rpc.ProvisioningClient()
if err != nil {
    return err
}

// Resolve one instance for the duration of a scan.
scan, err := client.Pin()
if err != nil {
    return err
}
count, err := scan.CountInventory(ctx)
if err != nil {
    return err
}

// Pass a raw token when performing an individual lookup for a user.
record, err := client.GetInventory(ctx, serial, servicerpc.WithBearerToken(token))
if err != nil {
    return err
}
_ = count
_ = record
```

Calls with no options send the discovered `X-API-KEY` and configured `X-INTERNAL-NAME`. `WithBearerToken` sends only `Authorization: Bearer <token>`. An empty token fails locally. The client returns bearer rejections to the caller without a service-only retry.

`ListInventory(ctx, offset, limit)` uses a zero-based offset and a positive limit. It retains OWPROV's registration ID, `created` in Unix seconds, raw platform, and placement values. A nil placement pointer means the field was absent or null. An empty string is an explicit empty assignment.

Use `errors.As(err, &httpErr)` with `var httpErr *owprov.HTTPError` to inspect the upstream HTTP status and, when present, OWPROV's numeric error code. An HTTP 404 is distinct from a discovery failure. Use `errors.Is(err, owprov.ErrMalformedResponse)` to detect an invalid success response. Deadline and cancellation errors preserve their context cause. With the default Fiber requester, a client deadline can return before the server observes cancellation. The context-aware transport work is tracked in [issue #35](https://github.com/routerarchitects/ow-common-mods/issues/35).

For some delegated role combinations OWPROV can return an empty `taglist` to a count request. A count request requires a numeric `count`, so the client returns `ErrMalformedResponse` for that response.

### Analytics (`servicerpc/analytics`)
- `GetTimepoints(ctx, req)`
- `GetDeviceInfo(ctx, boardID)`
- `GetWifiClientHistoryMACs(ctx, boardID, limit, offset)`

### Security (`servicerpc/owsec`)
- `ValidateToken(ctx, rawToken)`
  - strictly validates regular/administrator tokens by calling:
  - `GET /api/v1/validateToken?token=...`
  - returns success if the endpoint returns `200`
  - rejects subscriber tokens by default (does not call `/api/v1/validateSubToken`)

### Analytics input notes
- `GetWifiClientHistoryMACs(ctx, boardID, limit, offset)` requires:
  - non-empty `boardID`
  - `limit > 0`
  - `offset >= 0`

### Common transport (`servicerpc/common`)
- `NewServiceRPCBase(...)`
- `NewServiceRPCBaseWithDeps(...)`
- `(*ServiceRPCBase).Send(...)`
- `(*ServiceRPCBase).Logger()`

## Extension Points

Use custom DI when needed:
- custom resolver (DNS/static/etc.) by implementing `common.ServiceResolver`
- custom HTTP transport (retries, tracing, mock transport) by implementing `common.Requester`

This is especially useful for unit testing client behavior without live discovery/network.

## Request Behavior

`ServiceRPCBase.Send(...)`:
- validates required inputs
- resolves target service by name
- sets headers:
  - `X-API-KEY` (from resolved instance key)
  - `X-INTERNAL-NAME` (from config)
- sets `Content-Type: application/json` for non-empty request body
- returns wrapped `apperrors` on failures

## Configuration

`ServiceRpcConfig`:
- `TLSRootCA` (optional): PEM file path for custom root CA trust
- `InternalName` (required): sent in `X-INTERNAL-NAME` header

## Breaking Changes (Current)

- Client APIs now require `context.Context`.
- Internal module timeout config was removed; caller context controls timeout.
- Construction can fail early with validation/TLS errors (`error` return).
- `Validator` was replaced by `SecurityClient`.

## Testing Guidance

Recommended unit tests:
- resolver failures (`not found`, `invalid resolver`)
- requester failures and status-code mapping
- context timeout/cancellation propagation from caller
- single-endpoint behavior in `SecurityClient.ValidateToken`
