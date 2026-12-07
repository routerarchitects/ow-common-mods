// SPDX-License-Identifier: AGPL-3.0 OR LicenseRef-Commercial
// Copyright (c) 2025 Infernet Systems Pvt Ltd
// Portions copyright (c) Telecom Infra Project (TIP), BSD-3-Clause

package owprov

import (
	"strings"

	"github.com/routerarchitects/ra-common-mods/apperror"
)

const maxSerialNumberLength = 30

// InventoryRecord contains the fields used to identify and place an OWPROV
// registration. Placement pointers preserve explicit empty assignments.
type InventoryRecord struct {
	ID           string  `json:"id"`
	SerialNumber string  `json:"serialNumber"`
	Created      int64   `json:"created"`  // OWPROV creation time in Unix seconds.
	Modified     int64   `json:"modified"` // OWPROV last modification time in Unix seconds.
	Platform     string  `json:"platform"`
	DeviceType   string  `json:"deviceType"`
	Venue        *string `json:"venue"`
	Entity       *string `json:"entity"`
	Subscriber   *string `json:"subscriber"`
	Location     *string `json:"location"`
	Contact      *string `json:"contact"`
}

// Platform is always serialized by OWPROV and can be explicitly empty.
type inventoryRecordResponse struct {
	InventoryRecord
	Platform *string `json:"platform"`
	Modified *int64  `json:"modified"`
}

func (r *inventoryRecordResponse) registration() (InventoryRecord, error) {
	if r == nil || strings.TrimSpace(r.ID) == "" || r.Created <= 0 || r.Platform == nil {
		return InventoryRecord{}, malformedResponse("inventory record is missing its registration ID, serial number, creation time, or platform")
	}
	normalizedSerial, err := normalizeSerialNumber(r.SerialNumber)
	if err != nil {
		return InventoryRecord{}, malformedResponse("inventory record has an invalid serial number")
	}
	record := r.InventoryRecord
	record.SerialNumber = normalizedSerial
	record.Platform = *r.Platform
	if r.Modified != nil {
		record.Modified = *r.Modified
	}
	return record, nil
}

// normalizeSerialNumber normalizes and validates a device serial number using
// OWPROV conventions: trim whitespace, strip ':' and '-', lowercase, and require
// 1 to 30 hexadecimal characters.
func normalizeSerialNumber(serial string) (string, error) {
	trimmed := strings.TrimSpace(serial)
	if trimmed == "" {
		return "", apperror.New(apperror.CodeInvalidInput, "serial number is required")
	}
	var b strings.Builder
	b.Grow(len(trimmed))
	for _, r := range trimmed {
		switch {
		case r == ':' || r == '-':
			continue
		case r >= '0' && r <= '9', r >= 'a' && r <= 'f':
			b.WriteRune(r)
		case r >= 'A' && r <= 'F':
			b.WriteRune(r + ('a' - 'A'))
		default:
			return "", apperror.New(apperror.CodeInvalidInput, "serial number must be 1 to 30 hexadecimal characters")
		}
	}
	if b.Len() == 0 || b.Len() > maxSerialNumberLength {
		return "", apperror.New(apperror.CodeInvalidInput, "serial number must be 1 to 30 hexadecimal characters")
	}
	return b.String(), nil
}

// Venue contains the placement links used to resolve a venue's owner.
type Venue struct {
	ID         string  `json:"id"`
	Parent     *string `json:"parent"`
	Entity     *string `json:"entity"`
	Subscriber *string `json:"subscriber"`
}

// Entity identifies an owning organization in OWPROV.
type Entity struct {
	ID         string  `json:"id"`
	Parent     *string `json:"parent"`
	OperatorID *string `json:"operatorId"`
}
