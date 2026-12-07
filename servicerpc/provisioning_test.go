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

func TestProvisioningDiscoveryFailureReturnsInternalAndPreservesTimeout(t *testing.T) {
	requester, err := common.NewFiberRequester("")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("discovery not found or invalid input maps to internal for requests and Pin", func(t *testing.T) {
		for _, code := range []apperror.Code{apperror.CodeNotFound, apperror.CodeInvalidInput} {
			resolver := resolverFunc(func(string) (*common.ServiceInstance, error) {
				return nil, apperror.New(code, "resolver failure")
			})
			client := provisioningClient(t, resolver, requester)

			if _, err := client.Pin(); apperror.CodeOf(err) != apperror.CodeInternal {
				t.Fatalf("Pin() for %s expected CodeInternal, got %v", code, err)
			}
			if _, err := client.CountInventory(context.Background()); apperror.CodeOf(err) != apperror.CodeInternal {
				t.Fatalf("CountInventory() for %s expected CodeInternal, got %v", code, err)
			}
		}
	})

	t.Run("discovery timeout and cancellation errors are preserved", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			err      error
			expectIs error
		}{
			{name: "deadline exceeded", err: context.DeadlineExceeded, expectIs: context.DeadlineExceeded},
			{name: "canceled", err: context.Canceled, expectIs: context.Canceled},
			{name: "apperror timeout", err: apperror.New(apperror.CodeTimeout, "discovery timed out")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				resolver := resolverFunc(func(string) (*common.ServiceInstance, error) {
					return nil, tc.err
				})
				client := provisioningClient(t, resolver, requester)

				if _, err := client.Pin(); apperror.CodeOf(err) != apperror.CodeTimeout || (tc.expectIs != nil && !errors.Is(err, tc.expectIs)) {
					t.Fatalf("Pin() expected CodeTimeout (%v), got %v", tc.expectIs, err)
				}
				if _, err := client.CountInventory(context.Background()); apperror.CodeOf(err) != apperror.CodeTimeout || (tc.expectIs != nil && !errors.Is(err, tc.expectIs)) {
					t.Fatalf("CountInventory() expected CodeTimeout (%v), got %v", tc.expectIs, err)
				}
			})
		}
	})
}

func TestProvisioningUpstream404ReturnsCodeNotFoundAcrossLookups(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"ErrorCode":4041,"ErrorDescription":"missing"}`)
	}))
	defer server.Close()
	client := provisioningClient(t, discoveredOWPROV(t, server.URL), tlsRequester(t, server))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	for _, call := range []struct {
		name string
		fn   func() error
	}{
		{name: "GetInventory", fn: func() error { _, err := client.GetInventory(ctx, "abcdef123456"); return err }},
		{name: "GetVenue", fn: func() error { _, err := client.GetVenue(ctx, "venue-missing"); return err }},
		{name: "GetEntity", fn: func() error { _, err := client.GetEntity(ctx, "entity-missing"); return err }},
	} {
		t.Run(call.name, func(t *testing.T) {
			err := call.fn()
			if apperror.CodeOf(err) != apperror.CodeNotFound {
				t.Fatalf("expected CodeNotFound, got %v", err)
			}
			var upstream *owprov.HTTPError
			if !errors.As(err, &upstream) || upstream.StatusCode != http.StatusNotFound || upstream.ErrorCode == nil || *upstream.ErrorCode != 4041 {
				t.Fatalf("expected HTTP 404 with error code 4041, got %v", err)
			}
		})
	}
}

func TestProvisioningCancellationBeforeDiscoveryDispatchAndInFlight(t *testing.T) {
	t.Run("canceled before discovery skips discovery and http", func(t *testing.T) {
		var discoveryCalls atomic.Int32
		var httpCalls atomic.Int32
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			httpCalls.Add(1)
		}))
		defer server.Close()
		resolver := resolverFunc(func(string) (*common.ServiceInstance, error) {
			discoveryCalls.Add(1)
			return &common.ServiceInstance{Key: "k", PrivateEndPoint: server.URL}, nil
		})
		client := provisioningClient(t, resolver, tlsRequester(t, server))

		customCause := errors.New("caller aborted scan")
		ctx, cancel := context.WithCancelCause(context.Background())
		cancel(customCause)

		_, err := client.CountInventory(ctx)
		if apperror.CodeOf(err) != apperror.CodeTimeout || !errors.Is(err, context.Canceled) || !errors.Is(err, customCause) {
			t.Fatalf("expected CodeTimeout preserving context.Canceled and cause, got %v", err)
		}
		if discoveryCalls.Load() != 0 || httpCalls.Load() != 0 {
			t.Fatalf("expected zero discovery/HTTP calls, got discovery=%d http=%d", discoveryCalls.Load(), httpCalls.Load())
		}

		deadlineCtx, deadlineCancel := context.WithCancelCause(context.Background())
		deadlineCancel(context.DeadlineExceeded)
		_, deadlineErr := client.CountInventory(deadlineCtx)
		if apperror.CodeOf(deadlineErr) != apperror.CodeTimeout || !errors.Is(deadlineErr, context.Canceled) || !errors.Is(deadlineErr, context.DeadlineExceeded) {
			t.Fatalf("expected CodeTimeout preserving both context.Canceled and context.DeadlineExceeded, got %v", deadlineErr)
		}
	})

	t.Run("canceled during discovery skips http dispatch", func(t *testing.T) {
		var httpCalls atomic.Int32
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			httpCalls.Add(1)
		}))
		defer server.Close()
		ctx, cancel := context.WithCancel(context.Background())
		resolver := resolverFunc(func(string) (*common.ServiceInstance, error) {
			cancel()
			return &common.ServiceInstance{Key: "k", PrivateEndPoint: server.URL}, nil
		})
		client := provisioningClient(t, resolver, tlsRequester(t, server))

		_, err := client.CountInventory(ctx)
		if apperror.CodeOf(err) != apperror.CodeTimeout || !errors.Is(err, context.Canceled) {
			t.Fatalf("expected CodeTimeout preserving context.Canceled, got %v", err)
		}
		if httpCalls.Load() != 0 {
			t.Fatalf("expected zero HTTP calls after mid-discovery cancellation, got %d", httpCalls.Load())
		}
	})

	t.Run("canceled in-flight preserves context.Canceled", func(t *testing.T) {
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

		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			<-arrived
			cancel()
		}()
		_, err := client.CountInventory(ctx)
		if apperror.CodeOf(err) != apperror.CodeTimeout || !errors.Is(err, context.Canceled) {
			t.Fatalf("expected CodeTimeout preserving context.Canceled, got %v", err)
		}
	})
}

func TestProvisioningNormalizesSerialAndRejectsInvalidInputs(t *testing.T) {
	t.Run("normalizes MAC-formatted, uppercase, and 1-30 hex serials consistently", func(t *testing.T) {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.RequestURI {
			case "/api/v1/inventory?limit=10&offset=0":
				fmt.Fprint(w, `{"taglist":[{"id":"registration-1","serialNumber":"AABBCCDDEEFF","created":1796209331,"platform":"AP"},{"id":"registration-3","serialNumber":"0011223344556677","created":1796209332,"platform":"AP"}]}`)
			case "/api/v1/inventory/aabbccddeeff":
				fmt.Fprint(w, `{"id":"registration-1","serialNumber":"AABBCCDDEEFF","created":1796209331,"platform":"AP"}`)
			case "/api/v1/inventory/abcdef123456":
				fmt.Fprint(w, `{"id":"registration-2","serialNumber":"abcdef123456","created":1796209331,"platform":"AP"}`)
			case "/api/v1/inventory/0011223344556677":
				fmt.Fprint(w, `{"id":"registration-3","serialNumber":"0011223344556677","created":1796209332,"platform":"AP"}`)
			default:
				t.Errorf("unexpected requestURI = %q", r.RequestURI)
				http.NotFound(w, r)
			}
		}))
		defer server.Close()
		client := provisioningClient(t, discoveredOWPROV(t, server.URL), tlsRequester(t, server))
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()

		page, err := client.ListInventory(ctx, 0, 10)
		if err != nil || len(page) != 2 {
			t.Fatalf("ListInventory() expected 2 records, got %+v, %v", page, err)
		}
		if page[0].SerialNumber != "aabbccddeeff" || page[1].SerialNumber != "0011223344556677" {
			t.Fatalf("ListInventory() did not normalize serials consistently: %+v", page)
		}

		for _, tc := range []struct {
			input string
			want  string
		}{
			{input: "aabbccddeeff", want: "aabbccddeeff"},
			{input: "  AA:BB:CC:DD:EE:FF  ", want: "aabbccddeeff"},
			{input: "AA-BB-CC-DD-EE-FF", want: "aabbccddeeff"},
			{input: "AbCdEf123456", want: "abcdef123456"},
			{input: "0011223344556677", want: "0011223344556677"},
		} {
			record, err := client.GetInventory(ctx, tc.input)
			if err != nil {
				t.Fatalf("GetInventory(%q) unexpected error: %v", tc.input, err)
			}
			if record.SerialNumber != tc.want {
				t.Fatalf("GetInventory(%q) returned SerialNumber=%q, want %s", tc.input, record.SerialNumber, tc.want)
			}
		}
	})

	t.Run("rejects invalid serials, pagination, and record IDs before discovery", func(t *testing.T) {
		resolver := resolverFunc(func(string) (*common.ServiceInstance, error) {
			t.Fatal("invalid inputs must fail before discovery")
			return nil, nil
		})
		requester, err := common.NewFiberRequester("")
		if err != nil {
			t.Fatal(err)
		}
		client := provisioningClient(t, resolver, requester)
		ctx := context.Background()

		for _, serial := range []string{"", "   ", strings.Repeat("a", 31), "abcdef12345g", "aabb.ccdd.eeff", "../abcdef123456", "aa bb cc dd ee ff", "::::::::::::"} {
			if _, err := client.GetInventory(ctx, serial); apperror.CodeOf(err) != apperror.CodeInvalidInput {
				t.Errorf("GetInventory(%q) expected CodeInvalidInput, got %v", serial, err)
			}
		}

		for _, page := range []struct{ offset, limit int }{
			{-1, 10},
			{0, 0},
			{0, -1},
		} {
			if _, err := client.ListInventory(ctx, page.offset, page.limit); apperror.CodeOf(err) != apperror.CodeInvalidInput {
				t.Errorf("ListInventory(%d, %d) expected CodeInvalidInput, got %v", page.offset, page.limit, err)
			}
		}

		for _, id := range []string{"", "   ", " entity-1", "entity-1 ", "entity 1", "entity\u00a01", ".", "..", "a/b", `a\b`, "entity\n1", "entity\x001", "entity\x7f1"} {
			if _, err := client.GetVenue(ctx, id); apperror.CodeOf(err) != apperror.CodeInvalidInput {
				t.Errorf("GetVenue(%q) expected CodeInvalidInput, got %v", id, err)
			}
			if _, err := client.GetEntity(ctx, id); apperror.CodeOf(err) != apperror.CodeInvalidInput {
				t.Errorf("GetEntity(%q) expected CodeInvalidInput, got %v", id, err)
			}
		}
	})
}

func TestProvisioningEmptyPagesAndMalformedTaglist(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("offset") {
		case "0":
			fmt.Fprint(w, `{"taglist":[]}`)
		case "1":
			fmt.Fprint(w, `{"taglist":null}`)
		case "2":
			fmt.Fprint(w, `{}`)
		case "3":
			fmt.Fprint(w, `{"taglist":[{"id":"registration-1","serialNumber":"not-a-serial","created":1796209331,"platform":"AP"}]}`)
		default:
			fmt.Fprint(w, `{"taglist":[null]}`)
		}
	}))
	defer server.Close()
	client := provisioningClient(t, discoveredOWPROV(t, server.URL), tlsRequester(t, server))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	page, err := client.ListInventory(ctx, 0, 10)
	if err != nil || page == nil || len(page) != 0 {
		t.Fatalf("expected non-nil empty page, got %#v, %v", page, err)
	}
	for _, offset := range []int{1, 2, 3, 4} {
		if _, err := client.ListInventory(ctx, offset, 10); !errors.Is(err, owprov.ErrMalformedResponse) || apperror.CodeOf(err) != apperror.CodeInternal {
			t.Errorf("offset %d expected ErrMalformedResponse (CodeInternal), got %v", offset, err)
		}
	}
}

func TestProvisioningRejectsMismatchedResponseIdentifiers(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/inventory/abcdef123456":
			fmt.Fprint(w, `{"id":"registration-1","serialNumber":"112233445566","created":1796209331,"platform":"AP"}`)
		case "/api/v1/venue/venue-1":
			fmt.Fprint(w, `{"id":"venue-other"}`)
		case "/api/v1/entity/entity-1":
			fmt.Fprint(w, `{"id":"entity-other"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client := provisioningClient(t, discoveredOWPROV(t, server.URL), tlsRequester(t, server))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	if _, err := client.GetInventory(ctx, "abcdef123456"); !errors.Is(err, owprov.ErrMalformedResponse) {
		t.Errorf("GetInventory expected ErrMalformedResponse for mismatched serial, got %v", err)
	}
	if _, err := client.GetVenue(ctx, "venue-1"); !errors.Is(err, owprov.ErrMalformedResponse) {
		t.Errorf("GetVenue expected ErrMalformedResponse for mismatched ID, got %v", err)
	}
	if _, err := client.GetEntity(ctx, "entity-1"); !errors.Is(err, owprov.ErrMalformedResponse) {
		t.Errorf("GetEntity expected ErrMalformedResponse for mismatched ID, got %v", err)
	}
}

type requesterFunc func(context.Context, string, string, map[string]string, []byte) (common.Response, error)

func (send requesterFunc) Send(ctx context.Context, method, url string, headers map[string]string, body []byte) (common.Response, error) {
	return send(ctx, method, url, headers, body)
}

func TestProvisioningTransportErrorsNormalizeHTTPAndPreserveTimeout(t *testing.T) {
	resolver := discoveredOWPROV(t, "https://owprov.local")

	for _, tc := range []struct {
		name     string
		err      error
		wantCode apperror.Code
	}{
		{name: "not found from requester maps to internal", err: apperror.New(apperror.CodeNotFound, "secret-url-detail"), wantCode: apperror.CodeInternal},
		{name: "unauthorized from requester maps to internal", err: apperror.New(apperror.CodeUnauthorized, "secret-url-detail"), wantCode: apperror.CodeInternal},
		{name: "forbidden from requester maps to internal", err: apperror.New(apperror.CodeForbidden, "secret-url-detail"), wantCode: apperror.CodeInternal},
		{name: "invalid input from requester maps to internal", err: apperror.New(apperror.CodeInvalidInput, "secret-url-detail"), wantCode: apperror.CodeInternal},
		{name: "timeout from requester stays timeout", err: apperror.New(apperror.CodeTimeout, "secret-url-detail"), wantCode: apperror.CodeTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := provisioningClient(t, resolver, requesterFunc(func(context.Context, string, string, map[string]string, []byte) (common.Response, error) {
				return nil, tc.err
			}))

			_, err := client.GetInventory(context.Background(), "abcdef123456")
			if apperror.CodeOf(err) != tc.wantCode {
				t.Fatalf("expected %s, got %v", tc.wantCode, err)
			}
			if strings.Contains(err.Error(), "secret-url-detail") {
				t.Fatalf("expected sanitized transport error message, got %v", err)
			}
		})
	}
}

func TestProvisioningListInventoryDelta(t *testing.T) {
	t.Run("sends a fixed watermark including on the first bootstrap page", func(t *testing.T) {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.RequestURI {
			case "/api/v1/inventory?limit=200&modifiedAfter=0":
				fmt.Fprint(w, `{"taglist":[{"id":"registration-1","serialNumber":"aabbccddeeff","created":1796209331,"modified":0,"platform":"AP"}]}`)
			case "/api/v1/inventory?after=aabbccddeeff&limit=200&modifiedAfter=0":
				fmt.Fprint(w, `{"taglist":[]}`)
			case "/api/v1/inventory?limit=200&modifiedAfter=1796209400":
				fmt.Fprint(w, `{"taglist":[{"id":"registration-1","serialNumber":"aabbccddeeff","created":1796209331,"modified":1796209400,"platform":"AP"}]}`)
			case "/api/v1/inventory?after=aabbccddeeff&limit=200&modifiedAfter=1796209400":
				fmt.Fprint(w, `{"taglist":[]}`)
			default:
				t.Errorf("unexpected requestURI = %q", r.RequestURI)
				http.NotFound(w, r)
			}
		}))
		defer server.Close()
		client := provisioningClient(t, discoveredOWPROV(t, server.URL), tlsRequester(t, server))
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()

		bootstrap, err := client.ListInventoryDelta(ctx, "", 0, 200)
		if err != nil || len(bootstrap) != 1 || bootstrap[0].Modified != 0 {
			t.Fatalf("expected one legacy record with Modified=0, got %+v, %v", bootstrap, err)
		}
		end, err := client.ListInventoryDelta(ctx, bootstrap[0].SerialNumber, 0, 200)
		if err != nil || end == nil || len(end) != 0 {
			t.Fatalf("expected empty non-nil bootstrap continuation, got %#v, %v", end, err)
		}

		page, err := client.ListInventoryDelta(ctx, "", 1796209400, 200)
		if err != nil || len(page) != 1 || page[0].Modified != 1796209400 {
			t.Fatalf("expected one record with Modified=1796209400, got %+v, %v", page, err)
		}

		next, err := client.ListInventoryDelta(ctx, "  AA:BB:CC:DD:EE:FF  ", 1796209400, 200)
		if err != nil || next == nil || len(next) != 0 {
			t.Fatalf("expected empty non-nil delta page, got %#v, %v", next, err)
		}
	})

	t.Run("rejects invalid limit, modifiedAfter, and after before discovery", func(t *testing.T) {
		resolver := resolverFunc(func(string) (*common.ServiceInstance, error) {
			t.Fatal("invalid delta inputs must fail before discovery")
			return nil, nil
		})
		requester, err := common.NewFiberRequester("")
		if err != nil {
			t.Fatal(err)
		}
		client := provisioningClient(t, resolver, requester)
		ctx := context.Background()

		for _, tc := range []struct {
			name          string
			after         string
			modifiedAfter int64
			limit         int
		}{
			{name: "zero limit", limit: 0},
			{name: "negative limit", limit: -1},
			{name: "negative modifiedAfter", modifiedAfter: -1, limit: 10},
			{name: "invalid after serial", after: "not-hex!", limit: 10},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if _, err := client.ListInventoryDelta(ctx, tc.after, tc.modifiedAfter, tc.limit); apperror.CodeOf(err) != apperror.CodeInvalidInput {
					t.Fatalf("expected CodeInvalidInput, got %v", err)
				}
			})
		}
	})
}

func TestProvisioningInventoryModificationTime(t *testing.T) {
	for _, tc := range []struct {
		name          string
		field         string
		modifiedAfter int64
		wantModified  int64
		validDelta    bool
		validLegacy   bool
	}{
		{name: "missing", validLegacy: true},
		{name: "null", field: `,"modified":null`, validLegacy: true},
		{name: "negative", field: `,"modified":-1`, wantModified: -1, validLegacy: true},
		{name: "zero below watermark", field: `,"modified":0`, modifiedAfter: 1, validLegacy: true},
		{name: "positive below watermark", field: `,"modified":9`, modifiedAfter: 10, wantModified: 9, validLegacy: true},
		{name: "after watermark", field: `,"modified":11`, modifiedAfter: 10, wantModified: 11, validDelta: true, validLegacy: true},
		{name: "string", field: `,"modified":"10"`},
		{name: "fractional", field: `,"modified":10.5`},
		{name: "overflow", field: `,"modified":9223372036854775808`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := `{"id":"registration-1","serialNumber":"aabbccddeeff","created":10,"platform":"AP"` + tc.field + `}`
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/inventory/aabbccddeeff" {
					fmt.Fprint(w, payload)
					return
				}
				fmt.Fprintf(w, `{"taglist":[{"id":"registration-0","serialNumber":"11","created":10,"platform":"AP","modified":11},%s]}`, payload)
			}))
			defer server.Close()
			client := provisioningClient(t, discoveredOWPROV(t, server.URL), tlsRequester(t, server))
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()

			page, err := client.ListInventoryDelta(ctx, "", tc.modifiedAfter, 2)
			if tc.validDelta {
				if err != nil || len(page) != 2 || page[1].Modified != tc.wantModified {
					t.Fatalf("delta page = %+v, %v", page, err)
				}
			} else if page != nil || !errors.Is(err, owprov.ErrMalformedResponse) || apperror.CodeOf(err) != apperror.CodeInternal {
				t.Fatalf("expected no delta page and malformed response, got %+v, %v", page, err)
			}

			page, listErr := client.ListInventory(ctx, 0, 2)
			row, getErr := client.GetInventory(ctx, "aabbccddeeff")
			if tc.validLegacy {
				if listErr != nil || len(page) != 2 || page[1].Modified != tc.wantModified || getErr != nil || row.Modified != tc.wantModified {
					t.Fatalf("legacy list = %+v, %v; lookup = %+v, %v", page, listErr, row, getErr)
				}
			} else if !errors.Is(listErr, owprov.ErrMalformedResponse) || !errors.Is(getErr, owprov.ErrMalformedResponse) {
				t.Fatalf("expected malformed legacy responses, got list %v and lookup %v", listErr, getErr)
			}
		})
	}
}
