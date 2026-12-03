// SPDX-License-Identifier: AGPL-3.0 OR LicenseRef-Commercial
// Copyright (c) 2025 Infernet Systems Pvt Ltd
// Portions copyright (c) Telecom Infra Project (TIP), BSD-3-Clause

package owprov

// InventoryRecord contains the fields used to identify and place an OWPROV
// registration. Placement pointers preserve explicit empty assignments.
type InventoryRecord struct {
	ID           string  `json:"id"`
	SerialNumber string  `json:"serialNumber"`
	Created      int64   `json:"created"` // OWPROV creation time in Unix seconds.
	Platform     string  `json:"platform"`
	DeviceType   string  `json:"deviceType"`
	Venue        *string `json:"venue"`
	Entity       *string `json:"entity"`
	Subscriber   *string `json:"subscriber"`
	Location     *string `json:"location"`
	Contact      *string `json:"contact"`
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
