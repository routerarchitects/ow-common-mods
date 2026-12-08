// SPDX-License-Identifier: AGPL-3.0 OR LicenseRef-Commercial
// Copyright (c) 2025 Infernet Systems Pvt Ltd
// Portions copyright (c) Telecom Infra Project (TIP), BSD-3-Clause

package servicerpc

type ServiceRpcConfig struct {
	TLSRootCA string
	// InternalName is sent as X-INTERNAL-NAME on service-identity requests.
	InternalName string
}
