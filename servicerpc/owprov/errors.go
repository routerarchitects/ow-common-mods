// SPDX-License-Identifier: AGPL-3.0 OR LicenseRef-Commercial
// Copyright (c) 2025 Infernet Systems Pvt Ltd
// Portions copyright (c) Telecom Infra Project (TIP), BSD-3-Clause

package owprov

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/routerarchitects/ra-common-mods/apperror"
)

// ErrMalformedResponse indicates that a successful HTTP response did not
// match the OWPROV read contract.
var ErrMalformedResponse = errors.New("malformed OWPROV response")

// HTTPError reports an OWPROV HTTP failure. A non-nil ErrorCode is the numeric
// code returned by OWPROV. Server-provided descriptions are omitted.
type HTTPError struct {
	StatusCode int
	ErrorCode  *int
}

func (e *HTTPError) Error() string {
	if e.ErrorCode != nil {
		return fmt.Sprintf("HTTP %d (OWPROV error code %d)", e.StatusCode, *e.ErrorCode)
	}
	return fmt.Sprintf("HTTP %d", e.StatusCode)
}

func responseError(status int, body []byte) error {
	code := apperror.CodeInternal
	switch status {
	case http.StatusBadRequest:
		code = apperror.CodeInvalidInput
	case http.StatusUnauthorized:
		code = apperror.CodeUnauthorized
	case http.StatusForbidden:
		code = apperror.CodeForbidden
	case http.StatusNotFound:
		code = apperror.CodeNotFound
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		code = apperror.CodeTimeout
	}
	upstream := &HTTPError{StatusCode: status}
	var response struct {
		ErrorCode *int `json:"ErrorCode"`
	}
	if err := json.Unmarshal(body, &response); err == nil {
		upstream.ErrorCode = response.ErrorCode
	}
	return apperror.Wrap(code, "OWPROV request failed", upstream)
}

func malformedResponse(reason string) error {
	return apperror.Wrap(apperror.CodeInternal, reason, ErrMalformedResponse)
}
