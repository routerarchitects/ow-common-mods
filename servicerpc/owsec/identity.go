// SPDX-License-Identifier: AGPL-3.0 OR LicenseRef-Commercial
// Copyright (c) 2025 Infernet Systems Pvt Ltd
// Portions copyright (c) Telecom Infra Project (TIP), BSD-3-Clause

package owsec

import (
	"encoding/json"
	"strings"

	"github.com/routerarchitects/ra-common-mods/apperror"
)

// UserInfo contains the account fields returned by OWSEC validation.
type UserInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Email       string `json:"email"`
	UserRole    string `json:"userRole"`
	Owner       string `json:"owner"`
	Suspended   bool   `json:"suspended"`
	BlackListed bool   `json:"blackListed"`
}

// AuthIdentity is the account identity OWSEC resolved for a valid credential.
type AuthIdentity struct {
	UserInfo UserInfo `json:"userInfo"`
}

func decodeIdentity(body []byte) (*AuthIdentity, error) {
	var identity AuthIdentity
	if err := json.Unmarshal(body, &identity); err != nil || strings.TrimSpace(identity.UserInfo.ID) == "" {
		return nil, apperror.New(apperror.CodeInternal, "OWSEC validation response has invalid or missing userInfo")
	}
	return &identity, nil
}
