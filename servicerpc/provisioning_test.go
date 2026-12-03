// SPDX-License-Identifier: AGPL-3.0 OR LicenseRef-Commercial
// Copyright (c) 2025 Infernet Systems Pvt Ltd
// Portions copyright (c) Telecom Infra Project (TIP), BSD-3-Clause

package servicerpc_test

import (
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/routerarchitects/ow-common-mods/servicediscovery"
	"github.com/routerarchitects/ow-common-mods/servicerpc"
	"github.com/routerarchitects/ow-common-mods/servicerpc/common"
	"github.com/routerarchitects/ow-common-mods/servicerpc/owprov"
	"github.com/routerarchitects/ra-common-mods/apperror"
)

type resolverFunc func(string) (*common.ServiceInstance, error)

func (resolve resolverFunc) Resolve(name string) (*common.ServiceInstance, error) {
	return resolve(name)
}

func tlsRequester(t *testing.T, server *httptest.Server) *common.FiberRequester {
	t.Helper()
	caPath := filepath.Join(t.TempDir(), "ca.pem")
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	if err := os.WriteFile(caPath, certificate, 0o600); err != nil {
		t.Fatal(err)
	}
	requester, err := common.NewFiberRequester(caPath)
	if err != nil {
		t.Fatal(err)
	}
	return requester
}

func provisioningClient(t *testing.T, resolver common.ServiceResolver, requester common.Requester) *owprov.ProvisioningClient {
	t.Helper()
	base, err := common.NewServiceRPCBaseWithDeps(resolver, requester, "mango-fms", nil)
	if err != nil {
		t.Fatal(err)
	}
	client, err := owprov.NewProvisioningClient(base)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func discoveredOWPROV(t *testing.T, serverURL string) resolverFunc {
	t.Helper()
	return func(name string) (*common.ServiceInstance, error) {
		if name != "owprov" {
			t.Errorf("discovery service = %q, want owprov", name)
		}
		return &common.ServiceInstance{Key: "fixture-key", PrivateEndPoint: serverURL}, nil
	}
}

func TestProvisioningInventoryCountUsesIdentitySelectedForEachRequest(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.RequestURI != "/api/v1/inventory?countOnly=true" {
			t.Errorf("request = %s %s", r.Method, r.RequestURI)
		}
		if got := r.Header.Values("Authorization"); len(got) != 0 {
			if len(got) != 1 || got[0] != "Bearer fixture-token" || len(r.Header.Values("X-API-KEY")) != 0 || len(r.Header.Values("X-INTERNAL-NAME")) != 0 {
				t.Error("delegated request carried incorrect credentials")
			}
			fmt.Fprint(w, `{"count":1}`)
			return
		}
		if got := r.Header.Values("X-API-KEY"); len(got) != 1 || got[0] != "fixture-key" {
			t.Errorf("expected exactly one discovered API key header")
		}
		if got := r.Header.Values("X-INTERNAL-NAME"); len(got) != 1 || got[0] != "mango-fms" {
			t.Errorf("expected exactly one configured caller name header")
		}
		fmt.Fprint(w, `{"count":2}`)
	}))
	defer server.Close()
	client := provisioningClient(t, discoveredOWPROV(t, server.URL+"/"), tlsRequester(t, server))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if count, err := client.CountInventory(ctx, servicerpc.WithBearerToken("fixture-token")); err != nil || count != 1 {
		t.Fatalf("delegated count = %d, error = %v", count, err)
	}
	if count, err := client.CountInventory(ctx); err != nil || count != 2 {
		t.Fatalf("count = %d, error = %v", count, err)
	}
}

func TestProvisioningBearerRejectionPreservesOWPROVErrorWithoutFallback(t *testing.T) {
	const token = "fixture-token"
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if got := r.Header.Values("Authorization"); len(got) != 1 || got[0] != "Bearer "+token {
			t.Error("expected exactly one delegated bearer header")
		}
		if len(r.Header.Values("X-API-KEY")) != 0 || len(r.Header.Values("X-INTERNAL-NAME")) != 0 {
			t.Error("delegated request sent service identity headers")
		}
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"ErrorCode":8,"ErrorDescription":"rejected fixture-token"}`)
	}))
	defer server.Close()
	client := provisioningClient(t, discoveredOWPROV(t, server.URL), tlsRequester(t, server))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	_, err := client.CountInventory(ctx, servicerpc.WithBearerToken(token))
	var upstream *owprov.HTTPError
	if !errors.As(err, &upstream) || upstream.StatusCode != http.StatusForbidden || upstream.ErrorCode == nil || *upstream.ErrorCode != 8 {
		t.Fatalf("expected upstream HTTP 403 and error code 8, got %v", err)
	}
	if apperror.CodeOf(err) != apperror.CodeForbidden || strings.Contains(err.Error(), token) {
		t.Fatal("expected a forbidden error with the token redacted")
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("OWPROV requests = %d, want 1", got)
	}
}

func TestProvisioningInventoryPagePreservesRegistrationFields(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.RequestURI != "/api/v1/inventory?limit=200&offset=3" {
			t.Errorf("unexpected page request %s", r.RequestURI)
		}
		fmt.Fprint(w, `{"taglist":[{"id":"registration-1","serialNumber":"abcdef123456","created":1796209331,
			"platform":"AP","deviceType":"edgecore_eap101","venue":"venue-1","entity":"","subscriber":"subscriber-1"}]}`)
	}))
	defer server.Close()
	client := provisioningClient(t, discoveredOWPROV(t, server.URL), tlsRequester(t, server))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	page, err := client.ListInventory(ctx, 3, 200)
	if err != nil || len(page) != 1 {
		t.Fatalf("expected one inventory record, got %+v, %v", page, err)
	}
	record := page[0]
	if record.ID != "registration-1" || record.SerialNumber != "abcdef123456" || record.Created != 1796209331 ||
		record.Platform != "AP" || record.DeviceType != "edgecore_eap101" {
		t.Errorf("unexpected inventory identity or hardware fields: %+v", record)
	}
	if record.Venue == nil || *record.Venue != "venue-1" || record.Entity == nil || *record.Entity != "" ||
		record.Subscriber == nil || *record.Subscriber != "subscriber-1" || record.Location != nil {
		t.Errorf("placement fields did not preserve the supplied values and field presence: %+v", record)
	}
}

func TestProvisioningLookupsUseDistinctResourcePaths(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.RequestURI {
		case "/api/v1/inventory/abcdef123456":
			fmt.Fprint(w, `{"id":"registration-1","serialNumber":"abcdef123456","created":1796209331,"platform":"","venue":"venue?#1"}`)
		case "/api/v1/venue/venue%3F%231":
			fmt.Fprint(w, `{"id":"venue?#1","entity":"entity-1","parent":""}`)
		case "/api/v1/entity/entity-1":
			fmt.Fprint(w, `{"id":"entity-1"}`)
		default:
			t.Errorf("unexpected lookup %s", r.RequestURI)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client := provisioningClient(t, discoveredOWPROV(t, server.URL), tlsRequester(t, server))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	record, err := client.GetInventory(ctx, "abcdef123456")
	if err != nil || record.ID != "registration-1" || record.Venue == nil || *record.Venue != "venue?#1" {
		t.Fatalf("unexpected inventory lookup: %+v, %v", record, err)
	}
	venue, err := client.GetVenue(ctx, *record.Venue)
	if err != nil || venue.ID != "venue?#1" || venue.Parent == nil || *venue.Parent != "" || venue.Entity == nil || *venue.Entity != "entity-1" {
		t.Fatalf("unexpected venue lookup: %+v, %v", venue, err)
	}
	entity, err := client.GetEntity(ctx, *venue.Entity)
	if err != nil || entity.ID != "entity-1" {
		t.Fatalf("unexpected entity lookup: %+v, %v", entity, err)
	}
}

func TestProvisioningPinnedScanKeepsEndpointAndKeyTogether(t *testing.T) {
	serverA := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-KEY") != "key-a" {
			t.Error("instance A received a key from a different instance")
		}
		switch r.URL.Query().Get("countOnly") {
		case "true":
			fmt.Fprint(w, `{"count":1}`)
		default:
			fmt.Fprint(w, `{"taglist":[{"id":"registration-a","serialNumber":"abcdef123456","created":1796209331,"platform":"AP"}]}`)
		}
	}))
	defer serverA.Close()
	serverB := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-KEY") != "key-b" {
			t.Error("instance B received a key from a different instance")
		}
		fmt.Fprint(w, `{"count":2}`)
	}))
	defer serverB.Close()

	first := &common.ServiceInstance{Key: "key-a", PrivateEndPoint: serverA.URL}
	var resolutions int
	resolver := resolverFunc(func(string) (*common.ServiceInstance, error) {
		resolutions++
		if resolutions == 1 {
			return first, nil
		}
		return &common.ServiceInstance{Key: "key-b", PrivateEndPoint: serverB.URL}, nil
	})
	client := provisioningClient(t, resolver, tlsRequester(t, serverA))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	pinned, err := client.Pin()
	if err != nil {
		t.Fatal(err)
	}
	first.Key = "rotated-key"
	if count, err := pinned.CountInventory(ctx); err != nil || count != 1 {
		t.Fatalf("pinned count = %d, error = %v", count, err)
	}
	if page, err := pinned.ListInventory(ctx, 0, 1); err != nil || len(page) != 1 || page[0].ID != "registration-a" {
		t.Fatalf("pinned page = %+v, error = %v", page, err)
	}
	if count, err := client.CountInventory(ctx); err != nil || count != 2 {
		t.Fatalf("unpinned count = %d, error = %v", count, err)
	}
}

func TestProvisioningFactoryExposesClient(t *testing.T) {
	factory, err := servicerpc.NewServiceRpc(&servicediscovery.Discovery{}, servicerpc.ServiceRpcConfig{
		InternalName: "mango-fms",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if client, err := factory.ProvisioningClient(); err != nil || client == nil {
		t.Fatalf("expected an OWPROV client, got %v, %v", client, err)
	}
}

func TestProvisioningInvalidBearerFailsBeforeDiscovery(t *testing.T) {
	resolver := resolverFunc(func(string) (*common.ServiceInstance, error) {
		t.Fatal("an invalid bearer must fail before resolving the service")
		return nil, nil
	})
	requester, err := common.NewFiberRequester("")
	if err != nil {
		t.Fatal(err)
	}
	client := provisioningClient(t, resolver, requester)
	for _, token := range []string{"", " ", "Bearer already-prefixed", "fixture\r\n"} {
		if _, err := client.CountInventory(context.Background(), servicerpc.WithBearerToken(token)); apperror.CodeOf(err) != apperror.CodeInvalidInput {
			t.Fatalf("expected invalid input for an invalid bearer, got %v", err)
		}
	}
}

func TestProvisioningRejectsNonTLSDiscoveryEndpoint(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		fmt.Fprint(w, `{"count":0}`)
	}))
	defer server.Close()
	requester, err := common.NewFiberRequester("")
	if err != nil {
		t.Fatal(err)
	}
	client := provisioningClient(t, discoveredOWPROV(t, server.URL), requester)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := client.CountInventory(ctx); err == nil || requests.Load() != 0 {
		t.Fatal("expected an HTTP discovery endpoint to fail before the request")
	}
}

func TestProvisioningDistinguishesUpstreamFailureAndMalformedSuccess(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		code   apperror.Code
	}{
		{name: "unauthorized", status: http.StatusUnauthorized, code: apperror.CodeUnauthorized},
		{name: "not found", status: http.StatusNotFound, code: apperror.CodeNotFound},
		{name: "gateway timeout", status: http.StatusGatewayTimeout, code: apperror.CodeTimeout},
		{name: "unexpected success status", status: http.StatusNoContent, code: apperror.CodeInternal},
		{name: "invalid JSON", status: http.StatusOK, body: `{`, code: apperror.CodeInternal},
		{name: "old service-only response", status: http.StatusOK, body: `{"taglist":[]}`, code: apperror.CodeInternal},
		{name: "valid zero count", status: http.StatusOK, body: `{"count":0}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			client := provisioningClient(t, discoveredOWPROV(t, server.URL), tlsRequester(t, server))
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			count, err := client.CountInventory(ctx)
			if tc.code == "" {
				if err != nil || count != 0 {
					t.Fatalf("expected a valid zero count, got %d, %v", count, err)
				}
				return
			}
			if apperror.CodeOf(err) != tc.code {
				t.Fatalf("expected %s, got %v", tc.code, err)
			}
			if tc.status >= 200 && tc.status < 300 {
				if !errors.Is(err, owprov.ErrMalformedResponse) {
					t.Fatalf("expected a malformed-response error, got %v", err)
				}
				return
			}
			var upstream *owprov.HTTPError
			if !errors.As(err, &upstream) || upstream.StatusCode != tc.status {
				t.Fatalf("expected upstream HTTP status %d, got %v", tc.status, err)
			}
		})
	}
}

func TestProvisioningRejectsInventoryRecordsWithoutIdentityOrCreationTime(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/inventory" {
			fmt.Fprint(w, `{"taglist":[{}]}`)
			return
		}
		if r.URL.Path == "/api/v1/inventory/abcdef123456" {
			fmt.Fprint(w, `{"id":"registration-a","serialNumber":"abcdef123456","platform":""}`)
			return
		}
		fmt.Fprint(w, `{"id":"registration-b","serialNumber":"abcdef123457","created":1796209331}`)
	}))
	defer server.Close()
	client := provisioningClient(t, discoveredOWPROV(t, server.URL), tlsRequester(t, server))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := client.ListInventory(ctx, 0, 1); !errors.Is(err, owprov.ErrMalformedResponse) {
		t.Errorf("expected malformed page error for record without fields, got %v", err)
	}
	if _, err := client.GetInventory(ctx, "abcdef123456"); !errors.Is(err, owprov.ErrMalformedResponse) {
		t.Errorf("expected malformed lookup error for missing created time, got %v", err)
	}
	if _, err := client.GetInventory(ctx, "abcdef123457"); !errors.Is(err, owprov.ErrMalformedResponse) {
		t.Errorf("expected malformed lookup error for missing platform, got %v", err)
	}
}

func TestProvisioningDeadlinePreservesContextError(t *testing.T) {
	arrived := make(chan struct{}, 1)
	release := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		<-release
		fmt.Fprint(w, `{"count":0}`)
	}))
	defer server.Close()
	defer close(release)
	client := provisioningClient(t, discoveredOWPROV(t, server.URL), tlsRequester(t, server))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := client.CountInventory(ctx)
	select {
	case <-arrived:
	default:
		t.Fatal("request failed to reach the TLS server before the deadline")
	}
	if apperror.CodeOf(err) != apperror.CodeTimeout || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected the caller's deadline cause, got %v", err)
	}
}
