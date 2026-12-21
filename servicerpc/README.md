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
- `GatewayClient` for `owgw`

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
- `(*ServiceRpc).GatewayClient() (*owgw.GatewayClient, error)`
- `WithBearerToken(token)`

### Firmware upgrades (`servicerpc/owgw`)

`GatewayClient.SendFirmwareUpgradeCommand(ctx, req, opts...)` returns `(*owgw.CommandResponse, error)` and sends `POST /api/v1/device/{serialNumber}/upgrade` to OWGW's private HTTPS endpoint. The client uses the configured `TLSRootCA` and sends the discovered instance's `X-API-KEY` with the caller's `X-INTERNAL-NAME`. Pass `servicerpc.WithBearerToken(token)` to send only the delegated user's bearer token for that call.

```go
package firmware

import (
    "context"
    "time"

    "github.com/routerarchitects/ow-common-mods/servicerpc"
    "github.com/routerarchitects/ow-common-mods/servicerpc/owgw"
)

func submitOnlineUpgrade(ctx context.Context, rpc *servicerpc.ServiceRpc, serial, uri, gatewayEndpoint string) (*owgw.CommandResponse, error) {
    client, err := rpc.GatewayClient()
    if err != nil {
        return nil, err
    }

    ctx, cancel := context.WithTimeout(ctx, 165*time.Second)
    defer cancel()

    return client.SendFirmwareUpgradeCommand(ctx, owgw.UpgradeCommandRequest{
        SerialNumber:    serial,
        URI:             uri,
        GatewayEndpoint: gatewayEndpoint,
        OnlineOnly:      true,
    })
}
```

- Set `GatewayEndpoint` to the device's `owgw_endpoint` when the gateway that owns its connection is known. The client requires exactly one match among currently discovered OWGW private HTTPS URLs, ignoring trailing slashes on both sides. An empty value uses standard OWGW discovery. The endpoint stays local to the client and is omitted from the command body.
- Set `OnlineOnly: true` for immediate dispatch to a connected device. A nonzero `When` then fails validation before the POST. Leave `OnlineOnly` false to use the gateway's legacy scheduling and offline behavior. `When` is a Unix timestamp in seconds and zero requests immediate execution.
- Leave `KeepRedirector` nil to inherit the gateway default (`true`). Set it to a pointer to `false` to disable that behavior. Pass the firmware artifact in `URI`. Set `FirmwareSignature` when passing a pre-computed `FWsignature` query parameter so OWGW skips its own signing; leave it empty for unrestricted devices or when OWGW signs the command.

| Outcome | How to handle it |
| --- | --- |
| `CommandCompleted` (`completed`) | The device acknowledged the command. Track the `UUID` and `Executed` send timestamp in Unix seconds, then verify the installed firmware after reconnect. |
| `CommandTimedOut` (`timedout`) with nil error | OWGW confirmed the send (`Executed > 0`), and its device acknowledgement window expired while the device may still be downloading/validating. Retain lock/tracking and verify the installed firmware after reconnect before deciding whether to submit again. |
| `CommandPending` (`pending`) with nil error | OWGW accepted a legacy request for later dispatch. Track it by `UUID`. |
| `*owgw.UnexpectedCommandResultError` | Use `errors.As` to inspect `Result`. A `pending` response to an online-only request means the command may already be queued. A `timedout` or online-only `failed` response without a UUID, positive send timestamp, or explicit expected error code (`0` for `timedout`, nonzero for `failed`) leaves delivery or rejection unconfirmed—reconcile device state before retrying. |
| `owgw.ErrDeviceNotConnected` | Check with `errors.Is`. OWGW could not confirm a send to the device, including a disconnect during the send. |
| `owgw.ErrDeviceIsAlreadyBusy` | Check with `errors.Is`. The gateway's `ErrorDescription` can include the conflicting command's UUID. |
| `*owgw.DeviceCommandError` | Use `errors.As` and inspect `Result.ErrorCode` and `Result.ErrorText` for the device rejection or invalid acknowledgement. |
| `*owgw.HTTPError` | Use `errors.As` to inspect the HTTP status and any gateway admission details, including for offline and busy rejections. |
| `owgw.ErrGatewayRouting` | Check with `errors.Is`. An invalid, stale, or ambiguous explicit endpoint fails before the POST. The underlying error remains available for diagnosis. |
| Caller cancellation, deadline, or transport failure | Delivery is unconfirmed once the request is in flight. Use `errors.Is` for `context.Canceled` and `context.DeadlineExceeded`. |

Each call makes at most one HTTP attempt, with no retry, redirect following, or gateway failover. Set the caller deadline to cover gateway preparation such as firmware signing, OWGW's configurable `onlineOnly` device acknowledgement window (default 150 seconds, vs. 30 seconds for legacy upgrades), and the HTTP round trip (for example, 165 seconds). An in-flight request can continue at the gateway after the caller's deadline expires. The caller owns retry decisions.

Enable online-only upgrades after all gateways the caller can route to support the online-only contract. Older gateways can ignore `onlineOnly` and queue the command before the client sees a response. [Online-only firmware upgrade rollout](https://github.com/routerarchitects/ra-wlan-cloud-ucentralgw/issues/89)

### Provisioning (`servicerpc/owprov`)

`ProvisioningClient` exposes:
- `(*ProvisioningClient).Pin() (*ProvisioningClient, error)`
- `(*ProvisioningClient).CountInventory(ctx, opts...) (int64, error)`
- `(*ProvisioningClient).ListInventory(ctx, offset, limit, opts...) ([]InventoryRecord, error)`
- `(*ProvisioningClient).ListInventoryDelta(ctx, after, modifiedAfter, limit, opts...) ([]InventoryRecord, error)`
- `(*ProvisioningClient).GetInventory(ctx, serial, opts...) (InventoryRecord, error)`
- `(*ProvisioningClient).GetVenue(ctx, id, opts...) (Venue, error)`
- `(*ProvisioningClient).GetEntity(ctx, id, opts...) (Entity, error)`

All requests use the discovered OWPROV private HTTPS endpoint. Use an OWPROV build that includes the private authentication and `SYSTEM` inventory fix (`142d763`).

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

#### Authentication and Delegation
- Calls with no options send the discovered `X-API-KEY` and configured `X-INTERNAL-NAME`.
- `WithBearerToken(token)` sends only `Authorization: Bearer <token>`. An empty, whitespace-containing, or control-character token fails locally with `apperror.CodeInvalidInput` before discovery. Bearer rejections (`401`/`403`) are returned to the caller without a service-only retry.

#### Input Validation and Response Contracts
- `GetInventory(ctx, serial, opts...)` trims whitespace, strips `:` and `-`, lowercases, and validates a 1–30 hex device serial (`apperror.CodeInvalidInput` on invalid input). Both `GetInventory` and `ListInventory` normalize and validate returned `SerialNumber` values consistently (`ErrMalformedResponse` on invalid response serials).
- `ListInventory(ctx, offset, limit, opts...)` requires a zero-based `offset >= 0` and `limit > 0` (`apperror.CodeInvalidInput` otherwise). Valid empty pages return a non-nil empty slice. Each record preserves OWPROV's registration ID, `created` and `modified` in Unix seconds, raw `platform`, and placement pointers (`nil` = absent/null, `""` = explicit empty assignment).
- `ListInventoryDelta(ctx, after, modifiedAfter, limit, opts...)` sends `modifiedAfter` on every page. Start with `after=""` and `modifiedAfter=0` for an unfiltered bootstrap, or use a positive Unix timestamp in seconds for an inclusive lower bound. Keep the watermark fixed across the traversal and pass the last record's serial as the next `after` cursor. OWPROV sorts by serial number ascending. `limit` must be positive and a non-empty `after` follows the same 1–30 hex serial rule.
- Delta records must include an integer `modified` at or above the requested watermark. A zero-watermark scan accepts an explicit zero for legacy rows. A malformed row causes the entire page to fail with `ErrMalformedResponse`. Legacy offset listings and individual lookups continue to decode absent or null `modified` as zero.
- `GetVenue(ctx, id, opts...)` and `GetEntity(ctx, id, opts...)` require non-empty path-safe record identifiers without whitespace, control characters, `/`, `\`, `.`, or `..` (`apperror.CodeInvalidInput` otherwise), and reject mismatched response IDs with `ErrMalformedResponse`.

#### Error Contracts
- **Context cancellation & deadlines:** `ctx.Err()` is checked before service discovery and before HTTP dispatch. Cancellation and deadline errors return `apperror.CodeTimeout` and preserve `context.Canceled` / `context.DeadlineExceeded` (and any `context.Cause`). With the default Fiber requester, a client deadline can return before the server observes cancellation; context-aware transport work is tracked in [issue #35](https://github.com/routerarchitects/ow-common-mods/issues/35).
- **Discovery vs. upstream 404:** OWPROV service discovery failures (including no registered instance) return `apperror.CodeInternal`, while preserving timeout/cancellation errors. `apperror.CodeNotFound` is reserved for actual upstream HTTP `404` responses.
- **Upstream HTTP failures:** Inspect `*owprov.HTTPError` via `errors.As(err, &httpErr)` for `StatusCode` and optional OWPROV `ErrorCode` (`400` -> `CodeInvalidInput`, `401` -> `CodeUnauthorized`, `403` -> `CodeForbidden`, `404` -> `CodeNotFound`, `408`/`504` -> `CodeTimeout`, others -> `CodeInternal`).
- **Malformed responses:** Non-200 `2xx` statuses, invalid JSON, missing required registration fields, mismatched IDs/serials, or missing `count` / `taglist` fields return `apperror.CodeInternal` wrapping `owprov.ErrMalformedResponse`. For some delegated role combinations OWPROV can return an empty `taglist` to a count request, which returns `ErrMalformedResponse`.
- Verify the target OWPROV build with a known nonempty inventory and a scoped delegated user before release. Check the first and subsequent bootstrap pages, a positive watermark, and a delegated user with no visible inventory. In an isolated database, verify that failed count, list, and record lookups return HTTP `500` or `503` (`CodeInternal`), and that a genuinely missing record returns HTTP `404` (`CodeNotFound`). The server-side fixes cover [masked inventory count/list failures](https://github.com/routerarchitects/ra-wlan-cloud-owprov/issues/159), [false 404s from failed lookups](https://github.com/routerarchitects/ra-wlan-cloud-owprov/issues/162), and [the delegated empty-count response shape](https://github.com/routerarchitects/ra-wlan-cloud-owprov/issues/163).

#### Pinning Limitations
- `Pin()` captures one discovered OWPROV `ServiceInstance` (endpoint and API key) for a bounded series of requests.
- Pinning provides **endpoint and API-key consistency** only. It does **not** provide database snapshot isolation across pages, automatic failover if the pinned instance becomes unhealthy, or automatic API-key refresh/rotation (call `Pin()` on the original unpinned client to start a new scan; calling `Pin()` on an already pinned client retains the same instance).

#### Live integration tests

Run `go test . -mod=readonly -run '^TestProvisioningLive$' -count=1 -v` from `servicerpc/` with the following environment variables. The tests inject the discovery record and use the regular Fiber requester against the OWPROV private HTTPS listener.

| Variable | Fixture value |
| --- | --- |
| `OWPROV_LIVE_URL`, `OWPROV_LIVE_API_KEY` | Discovered OWPROV private HTTPS endpoint and service API key |
| `OWPROV_LIVE_CA` | PEM file for the fixture CA if the system trust store lacks it |
| `OWPROV_LIVE_SERIALS` | All fixture serial numbers, space-separated and sorted. Seed at least two rows and give the last serial a positive modification time above the first row's time. |
| `OWPROV_LIVE_MISSING_SERIAL` | A valid serial absent from the fixture |
| `OWPROV_LIVE_SCOPED_SERIALS`, `OWPROV_LIVE_SCOPED_TOKEN` | The sorted, nonempty subset visible to the delegated user and that user's bearer token |
| `OWPROV_LIVE_EMPTY_SCOPE_TOKEN` | Bearer token for a user allowed to read inventory with no visible records |

To check database failure handling, use a disposable OWPROV database. Disable caches or choose uncached records, then inject query failures for the inventory, venue, and entity tables while the HTTPS listener stays up. Keep the endpoint, API key, and CA settings. Set `OWPROV_LIVE_DB_FAILURE=1` and set `OWPROV_LIVE_FAILURE_SERIAL`, `OWPROV_LIVE_FAILURE_VENUE`, and `OWPROV_LIVE_FAILURE_ENTITY` to known fixture record identifiers. Run `go test . -mod=readonly -run '^TestProvisioningLiveDatabaseFailure$' -count=1 -v`. Restore the tables and rerun the healthy suite to verify recovery.

### Analytics (`servicerpc/analytics`)
- `GetTimepoints(ctx, req)`
- `GetDeviceInfo(ctx, boardID)`
- `GetWifiClientHistoryMACs(ctx, boardID, limit, offset)`

### Security (`servicerpc/owsec`)

- `ValidateToken(ctx, rawToken)` validates a regular or administrator token through `GET /api/v1/validateToken?token=...` and returns `(auth.Caller, error)`.
- `ValidateAPIKey(ctx, apiKey)` validates a public API key through `GET /api/v1/validateApiKey?apikey=...` and returns `(auth.Caller, error)`.

Both methods decode `userInfo` from the validation response and require a nonempty `userInfo.id`. A `404` for a bearer token means rejection. A `404` from the API-key validation endpoint is an internal failure. Pass `SecurityClient` directly to the [Fiber authentication middleware](../fiber/middleware/auth/README.md#owsec-integration).

The ServiceRPC workspace uses the sibling middleware module for checkout tests. For a tagged release, publish `fiber/middleware/v0.2.0` first, then run `GOWORK=off go mod tidy` and test ServiceRPC before tagging it.

### Analytics input notes
- `GetWifiClientHistoryMACs(ctx, boardID, limit, offset)` requires:
  - non-empty `boardID`
  - `limit > 0`
  - `offset >= 0`

### Common transport (`servicerpc/common`)
- `NewServiceRPCBase(...)`
- `NewServiceRPCBaseWithDeps(...)`
- `(*ServiceRPCBase).Pin(...)`
- `(*ServiceRPCBase).PinEndpoint(ctx, serviceName, privateEndpoint)`
- `(*ServiceRPCBase).Send(...)`
- `(*ServiceRPCBase).SendPrivate(...)`
- `(*ServiceRPCBase).Logger()`

In `servicediscovery` v0.2.0, `Store.GetAllServiceInstances` advances the round-robin cursor when listing multiple instances of a service. With round-robin ordering enabled, an explicit lookup through `PinEndpoint` can affect which instance the next default lookup selects.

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
