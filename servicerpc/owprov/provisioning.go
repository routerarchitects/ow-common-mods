// SPDX-License-Identifier: AGPL-3.0 OR LicenseRef-Commercial
// Copyright (c) 2025 Infernet Systems Pvt Ltd
// Portions copyright (c) Telecom Infra Project (TIP), BSD-3-Clause

package owprov

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"github.com/routerarchitects/ow-common-mods/servicerpc/common"
	"github.com/routerarchitects/ra-common-mods/apperror"
)

const (
	serviceName   = "owprov"
	inventoryPath = "/api/v1/inventory"
	venuePath     = "/api/v1/venue"
	entityPath    = "/api/v1/entity"
)

// ProvisioningClient reads OWPROV inventory and placement records.
type ProvisioningClient struct {
	deps *common.ServiceRPCBase
}

// NewProvisioningClient constructs a client with shared service RPC dependencies.
func NewProvisioningClient(deps *common.ServiceRPCBase) (*ProvisioningClient, error) {
	if deps == nil {
		return nil, apperror.New(apperror.CodeInternal, "dependencies cannot be nil")
	}
	return &ProvisioningClient{deps: deps}, nil
}

// Pin selects one discovered OWPROV instance for a scan. Call options still
// apply per request. Start a new scan with a fresh Pin if the instance fails.
//
// Pinning provides endpoint and API-key consistency for the scan only. It does
// not provide database snapshot isolation, automatic failover, or key refresh.
func (c *ProvisioningClient) Pin() (*ProvisioningClient, error) {
	if c == nil || c.deps == nil {
		return nil, apperror.New(apperror.CodeInternal, "provisioning client is not initialized")
	}
	deps, err := c.deps.Pin(serviceName)
	if err != nil {
		return nil, common.PrivateDiscoveryError(nil, err)
	}
	return &ProvisioningClient{deps: deps}, nil
}

// CountInventory returns the number of registrations visible to the caller.
func (c *ProvisioningClient) CountInventory(ctx context.Context, opts ...common.CallOption) (int64, error) {
	query := url.Values{"countOnly": {"true"}}
	var response struct {
		Count *int64 `json:"count"`
	}
	if err := c.get(ctx, inventoryPath+"?"+query.Encode(), &response, opts); err != nil {
		return 0, err
	}
	if response.Count == nil || *response.Count < 0 {
		return 0, malformedResponse("missing or invalid inventory count")
	}
	return *response.Count, nil
}

// ListInventory reads one zero-based inventory page in OWPROV's default serial
// number order. A valid empty page returns an empty slice.
func (c *ProvisioningClient) ListInventory(ctx context.Context, offset, limit int, opts ...common.CallOption) ([]InventoryRecord, error) {
	if offset < 0 || limit <= 0 {
		return nil, apperror.New(apperror.CodeInvalidInput, "inventory offset must be non-negative and limit must be positive")
	}
	query := url.Values{"offset": {strconv.Itoa(offset)}, "limit": {strconv.Itoa(limit)}}
	return c.listInventoryPage(ctx, query, nil, opts)
}

// ListInventoryDelta reads one keyset-paginated inventory page after the given
// serial cursor. A positive modifiedAfter includes records modified at or after
// that Unix timestamp in seconds. Zero starts an unfiltered traversal.
// A valid empty page returns an empty slice.
func (c *ProvisioningClient) ListInventoryDelta(ctx context.Context, after string, modifiedAfter int64, limit int, opts ...common.CallOption) ([]InventoryRecord, error) {
	if limit <= 0 {
		return nil, apperror.New(apperror.CodeInvalidInput, "inventory limit must be positive")
	}
	if modifiedAfter < 0 {
		return nil, apperror.New(apperror.CodeInvalidInput, "inventory modifiedAfter must be non-negative")
	}
	query := url.Values{
		"limit":         {strconv.Itoa(limit)},
		"modifiedAfter": {strconv.FormatInt(modifiedAfter, 10)},
	}
	if after != "" {
		normalizedAfter, err := normalizeSerialNumber(after)
		if err != nil {
			return nil, err
		}
		query.Set("after", normalizedAfter)
	}
	return c.listInventoryPage(ctx, query, &modifiedAfter, opts)
}

func (c *ProvisioningClient) listInventoryPage(ctx context.Context, query url.Values, modifiedAfter *int64, opts []common.CallOption) ([]InventoryRecord, error) {
	var response struct {
		Records []*inventoryRecordResponse `json:"taglist"`
	}
	if err := c.get(ctx, inventoryPath+"?"+query.Encode(), &response, opts); err != nil {
		return nil, err
	}
	if response.Records == nil {
		return nil, malformedResponse("inventory page is missing taglist")
	}
	records := make([]InventoryRecord, len(response.Records))
	for i, row := range response.Records {
		record, err := row.registration()
		if err != nil {
			return nil, err
		}
		if modifiedAfter != nil && (row.Modified == nil || record.Modified < *modifiedAfter) {
			return nil, malformedResponse("inventory delta record has a missing or invalid modification time")
		}
		records[i] = record
	}
	return records, nil
}

// GetInventory looks up an OWPROV registration by device serial number.
// Serial numbers are normalized and validated according to OWPROV conventions
// (trimmed, ':' and '-' stripped, lowercased, 1 to 30 hex characters).
func (c *ProvisioningClient) GetInventory(ctx context.Context, serial string, opts ...common.CallOption) (InventoryRecord, error) {
	normalizedSerial, err := normalizeSerialNumber(serial)
	if err != nil {
		return InventoryRecord{}, err
	}
	var row inventoryRecordResponse
	if err := c.get(ctx, inventoryPath+"/"+url.PathEscape(normalizedSerial), &row, opts); err != nil {
		return InventoryRecord{}, err
	}
	record, err := row.registration()
	if err != nil {
		return InventoryRecord{}, err
	}
	if record.SerialNumber != normalizedSerial {
		return InventoryRecord{}, malformedResponse("inventory lookup returned an unexpected record")
	}
	return record, nil
}

// GetVenue looks up the placement links for a venue by ID.
func (c *ProvisioningClient) GetVenue(ctx context.Context, id string, opts ...common.CallOption) (Venue, error) {
	var venue Venue
	if err := c.getRecord(ctx, venuePath, id, &venue, opts); err != nil {
		return Venue{}, err
	}
	if venue.ID != id {
		return Venue{}, malformedResponse("venue lookup returned an unexpected record")
	}
	return venue, nil
}

// GetEntity looks up an entity by ID.
func (c *ProvisioningClient) GetEntity(ctx context.Context, id string, opts ...common.CallOption) (Entity, error) {
	var entity Entity
	if err := c.getRecord(ctx, entityPath, id, &entity, opts); err != nil {
		return Entity{}, err
	}
	if entity.ID != id {
		return Entity{}, malformedResponse("entity lookup returned an unexpected record")
	}
	return entity, nil
}

func (c *ProvisioningClient) getRecord(ctx context.Context, path, id string, result any, opts []common.CallOption) error {
	if err := validateRecordID(id); err != nil {
		return err
	}
	return c.get(ctx, path+"/"+url.PathEscape(id), result, opts)
}

func validateRecordID(id string) error {
	if id == "" || strings.TrimSpace(id) != id || id == "." || id == ".." ||
		strings.ContainsAny(id, "/\\") ||
		strings.ContainsFunc(id, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return apperror.New(apperror.CodeInvalidInput, "record identifier must be a non-empty path segment without whitespace or control characters")
	}
	return nil
}

func (c *ProvisioningClient) get(ctx context.Context, endpoint string, result any, opts []common.CallOption) error {
	if c == nil || c.deps == nil {
		return apperror.New(apperror.CodeInternal, "provisioning client is not initialized")
	}
	resp, err := c.deps.SendPrivate(ctx, http.MethodGet, endpoint, nil, serviceName, opts...)
	if err != nil {
		return err
	}
	if resp == nil {
		return malformedResponse("empty response")
	}
	defer resp.Close()
	status := resp.StatusCode()
	if status != http.StatusOK {
		if status > http.StatusOK && status < http.StatusMultipleChoices {
			return malformedResponse("unexpected HTTP success status")
		}
		return responseError(status, resp.Body())
	}
	if err := json.Unmarshal(resp.Body(), result); err != nil {
		return malformedResponse("invalid JSON or unexpected field type")
	}
	return nil
}
