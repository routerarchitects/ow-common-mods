// SPDX-License-Identifier: AGPL-3.0 OR LicenseRef-Commercial
// Copyright (c) 2025 Infernet Systems Pvt Ltd
// Portions copyright (c) Telecom Infra Project (TIP), BSD-3-Clause

package servicerpc_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/routerarchitects/ow-common-mods/servicediscovery"
	"github.com/routerarchitects/ow-common-mods/servicerpc"
	"github.com/routerarchitects/ow-common-mods/servicerpc/common"
	"github.com/routerarchitects/ow-common-mods/servicerpc/owgw"
	"github.com/routerarchitects/ra-common-mods/apperror"
)

const upgradeUUID = "b0107cb2-8400-4cc8-859a-78f57a4c21ea"

const completedUpgrade = `{"UUID":"b0107cb2-8400-4cc8-859a-78f57a4c21ea","serialNumber":"24f5a207a130",
	"command":"upgrade","status":"completed","executed":1796209331,"errorCode":0,"errorText":""}`

func gatewayResponse(t *testing.T, status int, body string) (*owgw.GatewayClient, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(server.Close)
	return gatewayClient(t, discoveredOWGW(t, server.URL), server), &requests
}

func discoveredOWGW(t *testing.T, serverURL string) resolverFunc {
	t.Helper()
	return func(name string) (*common.ServiceInstance, error) {
		if name != "owgw" {
			t.Errorf("discovery service = %q, want owgw", name)
		}
		return &common.ServiceInstance{Key: "gateway-key", PrivateEndPoint: serverURL}, nil
	}
}

func gatewayClient(t *testing.T, resolver common.ServiceResolver, server *httptest.Server) *owgw.GatewayClient {
	t.Helper()
	base, err := common.NewServiceRPCBaseWithDeps(resolver, tlsRequester(t, server), "mango-fms", nil)
	if err != nil {
		t.Fatal(err)
	}
	client, err := owgw.NewGatewayClient(base)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func upgradeRequest() owgw.UpgradeCommandRequest {
	return owgw.UpgradeCommandRequest{
		SerialNumber: "24f5a207a130",
		URI:          "https://artifacts.example/firmware.bin?build=42",
		OnlineOnly:   true,
	}
}

func TestGatewaySendsImmediateUpgradeThroughDefaultDiscovery(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodPost || r.RequestURI != "/api/v1/device/24f5a207a130/upgrade" {
			t.Errorf("request = %s %s", r.Method, r.RequestURI)
		}
		for key, want := range map[string][]string{
			"X-API-KEY":       {"gateway-key"},
			"X-INTERNAL-NAME": {"mango-fms"},
			"Content-Type":    {"application/json"},
			"Authorization":   nil,
		} {
			if !reflect.DeepEqual(r.Header.Values(key), want) {
				t.Errorf("%s header = %q, want %q", key, r.Header.Values(key), want)
			}
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		wantBody := map[string]any{
			"serialNumber": "24f5a207a130",
			"uri":          "https://artifacts.example/firmware.bin?build=42",
			"onlineOnly":   true,
		}
		if !reflect.DeepEqual(body, wantBody) {
			t.Errorf("body = %#v, want %#v", body, wantBody)
		}
		fmt.Fprint(w, completedUpgrade)
	}))
	defer server.Close()
	client := gatewayClient(t, discoveredOWGW(t, server.URL+"///"), server)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	result, err := client.SendFirmwareUpgradeCommand(ctx, upgradeRequest())
	want := owgw.CommandResponse{UUID: upgradeUUID, SerialNumber: "24f5a207a130", Command: "upgrade", Status: owgw.CommandCompleted, Executed: 1796209331}
	if err != nil || result == nil || *result != want {
		t.Fatalf("result = %+v, error = %v, want %+v", result, err, want)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("upgrade requests = %d, want 1", got)
	}
}

func TestGatewaySchedulesLegacyUpgradeWithDelegatedIdentity(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if got := r.Header.Values("Authorization"); !reflect.DeepEqual(got, []string{"Bearer operator-token"}) {
			t.Errorf("Authorization headers = %q", got)
		}
		if len(r.Header.Values("X-API-KEY")) != 0 || len(r.Header.Values("X-INTERNAL-NAME")) != 0 {
			t.Error("delegated request carried service identity headers")
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		wantBody := map[string]any{
			"serialNumber":   "24f5a207a130",
			"uri":            "https://artifacts.example/firmware.bin?build=42",
			"when":           float64(1796295600),
			"keepRedirector": false,
		}
		if !reflect.DeepEqual(body, wantBody) {
			t.Errorf("body = %#v, want %#v", body, wantBody)
		}
		fmt.Fprint(w, `{"UUID":"b0107cb2-8400-4cc8-859a-78f57a4c21ea","status":"pending","when":1796295600,"executed":0,"errorCode":0,"errorText":""}`)
	}))
	defer server.Close()
	client := gatewayClient(t, discoveredOWGW(t, server.URL), server)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	req := upgradeRequest()
	req.OnlineOnly = false
	req.When = 1796295600
	keepRedirector := false
	req.KeepRedirector = &keepRedirector
	result, err := client.SendFirmwareUpgradeCommand(ctx, req, servicerpc.WithBearerToken("operator-token"))
	if err != nil || result == nil || result.Status != owgw.CommandPending || result.UUID != upgradeUUID || result.Executed != 0 {
		t.Fatalf("expected scheduled command, got %+v, %v", result, err)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("upgrade requests = %d, want 1", got)
	}
}

func TestGatewayReturnsConfirmedSendWhenAcknowledgementTimesOut(t *testing.T) {
	client, requests := gatewayResponse(t, http.StatusOK, `{"UUID":"b0107cb2-8400-4cc8-859a-78f57a4c21ea",
		"status":"timedout","executed":1796209331,"errorCode":0,"errorText":""}`)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	result, err := client.SendFirmwareUpgradeCommand(ctx, upgradeRequest())
	if err != nil || result == nil || result.Status != owgw.CommandTimedOut || result.UUID != upgradeUUID || result.Executed != 1796209331 || result.ErrorCode != 0 {
		t.Fatalf("expected confirmed send with acknowledgement timeout, got %+v, %v", result, err)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("upgrade requests = %d, want 1", got)
	}
}

func TestGatewayRequiresDispatchEvidenceForAcknowledgementTimeout(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "missing UUID", body: `{"status":"timedout","executed":1796209331,"errorCode":0}`},
		{name: "missing timestamp", body: `{"UUID":"b0107cb2-8400-4cc8-859a-78f57a4c21ea","status":"timedout","errorCode":0}`},
		{name: "zero timestamp", body: `{"UUID":"b0107cb2-8400-4cc8-859a-78f57a4c21ea","status":"timedout","executed":0,"errorCode":0}`},
		{name: "missing error code", body: `{"UUID":"b0107cb2-8400-4cc8-859a-78f57a4c21ea","status":"timedout","executed":1796209331}`},
		{name: "null error code", body: `{"UUID":"b0107cb2-8400-4cc8-859a-78f57a4c21ea","status":"timedout","executed":1796209331,"errorCode":null}`},
		{name: "nonzero error code", body: `{"UUID":"b0107cb2-8400-4cc8-859a-78f57a4c21ea","status":"timedout","executed":1796209331,"errorCode":7}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, requests := gatewayResponse(t, http.StatusOK, tc.body)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			result, err := client.SendFirmwareUpgradeCommand(ctx, upgradeRequest())
			var unexpected *owgw.UnexpectedCommandResultError
			if result != nil || !errors.As(err, &unexpected) || unexpected.Result.Status != owgw.CommandTimedOut {
				t.Fatalf("expected unconfirmed dispatch, got %+v, %v", result, err)
			}
			if got := requests.Load(); got != 1 {
				t.Fatalf("upgrade requests = %d, want 1", got)
			}
		})
	}
}

func TestGatewayRejectsUnexpectedOnlineOnlyResults(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		uuid string
	}{
		{name: "pending with UUID", body: `{"UUID":"b0107cb2-8400-4cc8-859a-78f57a4c21ea","status":"pending","executed":0,"errorCode":0}`, uuid: upgradeUUID},
		{name: "pending without UUID", body: `{"status":"pending"}`},
		{name: "incomplete completion", body: `{"UUID":"b0107cb2-8400-4cc8-859a-78f57a4c21ea","status":"completed","errorCode":0}`, uuid: upgradeUUID},
		{name: "unknown status", body: `{"status":"scheduled"}`},
		{name: "missing command", body: `{"count":1}`},
		{name: "malformed JSON", body: `<html>unexpected gateway response</html>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, requests := gatewayResponse(t, http.StatusOK, tc.body)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			result, err := client.SendFirmwareUpgradeCommand(ctx, upgradeRequest())
			var unexpected *owgw.UnexpectedCommandResultError
			if result != nil || !errors.As(err, &unexpected) || unexpected.Result.UUID != tc.uuid {
				t.Fatalf("expected unexpected result with UUID %q, got %+v, %v", tc.uuid, result, err)
			}
			if got := requests.Load(); got != 1 {
				t.Fatalf("upgrade requests = %d, want 1", got)
			}
		})
	}
}

func TestGatewayClassifiesAdmissionErrorsAndPreservesGatewayDetails(t *testing.T) {
	for _, tc := range []struct {
		name        string
		status      int
		description string
		want        error
	}{
		{name: "offline", status: http.StatusBadRequest, description: "1033: Device is not currently connected.", want: owgw.ErrDeviceNotConnected},
		{name: "busy", status: http.StatusBadRequest, description: "1145: Device is already executing a command. Please try later. (UUID=" + upgradeUUID + " Command=upgrade)", want: owgw.ErrDeviceIsAlreadyBusy},
		{name: "signature required", status: http.StatusBadRequest, description: "1146: Device requires device signature to be provided."},
		{name: "server failure with offline number", status: http.StatusInternalServerError, description: "1033: Device is not currently connected."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"ErrorCode":%d,"ErrorDescription":%q,"ErrorDetails":"POST"}`, tc.status, tc.description)
			client, requests := gatewayResponse(t, tc.status, body)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			result, err := client.SendFirmwareUpgradeCommand(ctx, upgradeRequest())
			var upstream *owgw.HTTPError
			if result != nil || !errors.As(err, &upstream) || upstream.StatusCode != tc.status || upstream.ErrorCode == nil || *upstream.ErrorCode != tc.status ||
				upstream.ErrorDescription != tc.description || upstream.ErrorDetails != "POST" {
				t.Fatalf("expected structured gateway rejection, got %+v, %v", result, err)
			}
			for _, kind := range []error{owgw.ErrDeviceNotConnected, owgw.ErrDeviceIsAlreadyBusy} {
				if errors.Is(err, kind) != (tc.want == kind) {
					t.Errorf("errors.Is(%v, %v) does not match expected classification %v", err, kind, tc.want)
				}
			}
			if got := requests.Load(); got != 1 {
				t.Fatalf("upgrade requests = %d, want 1", got)
			}
		})
	}
}

func TestGatewayPreservesFailedDeviceCommands(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		legacy bool
		code   uint64
		text   string
	}{
		{name: "rejected upgrade", status: http.StatusBadRequest, code: 9223372036854775813, text: "Failed to validate image"},
		{name: "invalid device reply", status: http.StatusBadRequest, code: 1, text: "Invalid upgrade acknowledgement"},
		{name: "invalid legacy device reply", status: http.StatusOK, legacy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"UUID":%q,"status":"failed","executed":1796209331,"errorCode":%d,"errorText":%q}`, upgradeUUID, tc.code, tc.text)
			client, requests := gatewayResponse(t, tc.status, body)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			req := upgradeRequest()
			req.OnlineOnly = !tc.legacy
			result, err := client.SendFirmwareUpgradeCommand(ctx, req)
			var failed *owgw.DeviceCommandError
			var upstream *owgw.HTTPError
			want := owgw.CommandResponse{UUID: upgradeUUID, Status: owgw.CommandFailed, Executed: 1796209331, ErrorCode: tc.code, ErrorText: tc.text}
			if result != nil || !errors.As(err, &failed) || failed.Result != want || errors.As(err, &upstream) {
				t.Fatalf("expected failed device command %+v, got %+v, %v", want, result, err)
			}
			if got := requests.Load(); got != 1 {
				t.Fatalf("upgrade requests = %d, want 1", got)
			}
		})
	}
}

func TestGatewayRejectsInvalidUpgradeBeforeDispatch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*owgw.UpgradeCommandRequest)
	}{
		{name: "online-only positive schedule", mutate: func(req *owgw.UpgradeCommandRequest) { req.When = 1796295600 }},
		{name: "online-only negative schedule", mutate: func(req *owgw.UpgradeCommandRequest) { req.When = -1 }},
		{name: "missing serial number", mutate: func(req *owgw.UpgradeCommandRequest) { req.SerialNumber = "" }},
		{name: "serial number containing a path", mutate: func(req *owgw.UpgradeCommandRequest) { req.SerialNumber = "../other" }},
		{name: "missing firmware URI", mutate: func(req *owgw.UpgradeCommandRequest) { req.URI = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, requests := gatewayResponse(t, http.StatusOK, completedUpgrade)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			req := upgradeRequest()
			tc.mutate(&req)
			result, err := client.SendFirmwareUpgradeCommand(ctx, req)
			if result != nil || apperror.CodeOf(err) != apperror.CodeInvalidInput {
				t.Fatalf("expected local validation error, got %+v, %v", result, err)
			}
			if got := requests.Load(); got != 0 {
				t.Fatalf("upgrade requests = %d, want 0", got)
			}
		})
	}
}

func TestGatewayFactoryExposesClient(t *testing.T) {
	factory, err := servicerpc.NewServiceRpc(&servicediscovery.Discovery{}, servicerpc.ServiceRpcConfig{InternalName: "mango-fms"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if client, err := factory.GatewayClient(); err != nil || client == nil {
		t.Fatalf("expected an OWGW client, got %v, %v", client, err)
	}
}

func TestGatewayDoesNotFollowUpgradeRedirect(t *testing.T) {
	var received, redirected atomic.Int32
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirected.Add(1)
		fmt.Fprint(w, completedUpgrade)
	}))
	defer target.Close()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received.Add(1)
		w.Header().Set("Location", target.URL+r.RequestURI)
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	client := gatewayClient(t, discoveredOWGW(t, server.URL), server)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	result, err := client.SendFirmwareUpgradeCommand(ctx, upgradeRequest())
	var upstream *owgw.HTTPError
	if result != nil || !errors.As(err, &upstream) || upstream.StatusCode != http.StatusTemporaryRedirect {
		t.Fatalf("expected HTTP 307 rejection, got %+v, %v", result, err)
	}
	if received.Load() != 1 || redirected.Load() != 0 {
		t.Fatalf("upgrade requests at origin = %d, at redirect target = %d", received.Load(), redirected.Load())
	}
}

func TestGatewayDoesNotRetryAfterConnectionDrops(t *testing.T) {
	var received atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received.Add(1)
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		conn.Close()
	}))
	defer server.Close()
	client := gatewayClient(t, discoveredOWGW(t, server.URL), server)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	result, err := client.SendFirmwareUpgradeCommand(ctx, upgradeRequest())
	var upstream *owgw.HTTPError
	if result != nil || apperror.CodeOf(err) != apperror.CodeInternal || errors.As(err, &upstream) {
		t.Fatalf("expected an RPC failure with unconfirmed delivery, got %+v, %v", result, err)
	}
	if got := received.Load(); got != 1 {
		t.Fatalf("upgrade requests = %d, want 1", got)
	}
}

func TestGatewayPreservesInFlightContextErrors(t *testing.T) {
	for _, want := range []error{context.DeadlineExceeded, context.Canceled} {
		t.Run(want.Error(), func(t *testing.T) {
			customCause := errors.New("upgrade caller ended the request")
			ctx, deadlineCancel := context.WithTimeoutCause(context.Background(), time.Second, customCause)
			defer deadlineCancel()
			ctx, cancel := context.WithCancelCause(ctx)
			defer cancel(nil)
			var received atomic.Int32
			release := make(chan struct{})
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				received.Add(1)
				if want == context.Canceled {
					cancel(customCause)
				}
				<-release
				fmt.Fprint(w, completedUpgrade)
			}))
			defer server.Close()
			defer close(release)
			client := gatewayClient(t, discoveredOWGW(t, server.URL), server)

			result, err := client.SendFirmwareUpgradeCommand(ctx, upgradeRequest())
			if result != nil || apperror.CodeOf(err) != apperror.CodeTimeout || !errors.Is(err, want) || !errors.Is(err, customCause) {
				t.Fatalf("expected unconfirmed delivery with %v and custom cause, got %+v, %v", want, result, err)
			}
			if got := received.Load(); got != 1 {
				t.Fatalf("upgrade requests = %d, want 1", got)
			}
		})
	}
}
