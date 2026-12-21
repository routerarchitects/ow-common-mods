// SPDX-License-Identifier: AGPL-3.0 OR LicenseRef-Commercial
// Copyright (c) 2025 Infernet Systems Pvt Ltd
// Portions copyright (c) Telecom Infra Project (TIP), BSD-3-Clause

package owsec

import (
	"encoding/json"
	"strings"

	"github.com/routerarchitects/ow-common-mods/fiber/middleware/auth"
	"github.com/routerarchitects/ra-common-mods/apperror"
)

func decodeCaller(body []byte) (auth.Caller, error) {
	var identity struct {
		UserInfo auth.Caller `json:"userInfo"`
	}
	if err := json.Unmarshal(body, &identity); err != nil || strings.TrimSpace(identity.UserInfo.ID) == "" {
		return auth.Caller{}, apperror.New(apperror.CodeInternal, "OWSEC validation response has invalid or missing userInfo")
	}
	return identity.UserInfo, nil
}
