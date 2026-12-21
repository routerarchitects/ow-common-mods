// SPDX-License-Identifier: AGPL-3.0 OR LicenseRef-Commercial
// Copyright (c) 2025 Infernet Systems Pvt Ltd
// Portions copyright (c) Telecom Infra Project (TIP), BSD-3-Clause

package servicerpc

import (
	"log/slog"

	"github.com/routerarchitects/ow-common-mods/servicediscovery"
	"github.com/routerarchitects/ow-common-mods/servicerpc/analytics"
	"github.com/routerarchitects/ow-common-mods/servicerpc/common"
	"github.com/routerarchitects/ow-common-mods/servicerpc/owgw"
	"github.com/routerarchitects/ow-common-mods/servicerpc/owprov"
	"github.com/routerarchitects/ow-common-mods/servicerpc/owsec"
)

type ServiceRpc struct {
	deps *common.ServiceRPCBase
}

// CallOption configures one private service request.
type CallOption = common.CallOption

// WithBearerToken delegates a private service request to the given user token.
// Pass the raw token without the Bearer prefix.
func WithBearerToken(token string) CallOption {
	return common.WithBearerToken(token)
}

// NewServiceRpc constructs service clients backed by discovery + HTTP requester.
//
// All runtime API calls from returned clients expect caller-provided ctx with
// timeout/deadline.
func NewServiceRpc(
	discovery *servicediscovery.Discovery,
	cfg ServiceRpcConfig,
	logger *slog.Logger,
) (*ServiceRpc, error) {
	base, err := common.NewServiceRPCBase(discovery, cfg.TLSRootCA, cfg.InternalName, logger)
	if err != nil {
		return nil, err
	}
	return &ServiceRpc{deps: base}, nil
}

func (f *ServiceRpc) AnalyticsClient() (*analytics.AnalyticsClient, error) {
	return analytics.NewAnalyticsClient(f.deps)
}

func (f *ServiceRpc) SecurityClient() (*owsec.SecurityClient, error) {
	return owsec.NewSecurityClient(f.deps)
}

// ProvisioningClient constructs the typed OWPROV client.
func (f *ServiceRpc) ProvisioningClient() (*owprov.ProvisioningClient, error) {
	return owprov.NewProvisioningClient(f.deps)
}

// GatewayClient constructs the typed OWGW client.
func (f *ServiceRpc) GatewayClient() (*owgw.GatewayClient, error) {
	return owgw.NewGatewayClient(f.deps)
}
