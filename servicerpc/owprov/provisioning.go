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
		records[i] = record
	}
	return records, nil
}

// GetInventory looks up an OWPROV registration by device serial number.
// Serial numbers are normalized and validated according to OWPROV's 12-hex
// canonical format (trimmed, ':' and '-' stripped, lowercased).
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
	recordSerial, err := normalizeSerialNumber(record.SerialNumber)
	if err != nil || recordSerial != normalizedSerial {
		return InventoryRecord{}, malformedResponse("inventory lookup returned an unexpected record")
	}
	record.SerialNumber = recordSerial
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
		strings.ContainsFunc(id, func(r rune) bool { return r <= ' ' || r == 0x7f || unicode.IsControl(r) }) {
		return apperror.New(apperror.CodeInvalidInput, "record identifier must be a non-empty path segment without whitespace or control characters")
	}
	return nil
}

func normalizeSerialNumber(serial string) (string, error) {
	trimmed := strings.TrimSpace(serial)
	if trimmed == "" {
		return "", apperror.New(apperror.CodeInvalidInput, "serial number is required")
	}
	var b strings.Builder
	b.Grow(12)
	for _, r := range trimmed {
		switch {
		case r == ':' || r == '-':
			continue
		case r >= '0' && r <= '9', r >= 'a' && r <= 'f':
			b.WriteRune(r)
		case r >= 'A' && r <= 'F':
			b.WriteRune(r + ('a' - 'A'))
		default:
			return "", apperror.New(apperror.CodeInvalidInput, "serial number must be 12 hexadecimal characters")
		}
	}
	if b.Len() != 12 {
		return "", apperror.New(apperror.CodeInvalidInput, "serial number must be 12 hexadecimal characters")
	}
	return b.String(), nil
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
