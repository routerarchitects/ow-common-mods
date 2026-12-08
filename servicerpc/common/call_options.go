// SPDX-License-Identifier: AGPL-3.0 OR LicenseRef-Commercial
// Copyright (c) 2025 Infernet Systems Pvt Ltd
// Portions copyright (c) Telecom Infra Project (TIP), BSD-3-Clause

package common

import (
	"strings"

	"github.com/routerarchitects/ra-common-mods/apperror"
)

// CallOption configures one private service request.
type CallOption func(*callOptions) error

type callOptions struct {
	bearerToken  string
	privateHTTPS bool
}

// WithBearerToken selects delegated user identity for one request. Pass the
// raw token without the Bearer prefix. An invalid token fails locally.
func WithBearerToken(token string) CallOption {
	return func(options *callOptions) error {
		if token == "" || strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r >= 0x7f }) {
			return apperror.New(apperror.CodeInvalidInput, "bearer token must be a non-empty raw token")
		}
		if options.bearerToken != "" {
			return apperror.New(apperror.CodeInvalidInput, "bearer token option supplied more than once")
		}
		options.bearerToken = token
		return nil
	}
}
