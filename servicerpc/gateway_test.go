// SPDX-License-Identifier: AGPL-3.0 OR LicenseRef-Commercial
// Copyright (c) 2025 Infernet Systems Pvt Ltd
// Portions copyright (c) Telecom Infra Project (TIP), BSD-3-Clause

package servicerpc_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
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

type gatewayDiscoveryFixture struct {
	resolverFunc
	list func(string) ([]common.ServiceInstance, error)
}

func (d gatewayDiscoveryFixture) ListInstances(serviceName string) ([]common.ServiceInstance, error) {
	return d.list(serviceName)
}

func TestGatewayRoutesUpgradeToTheDiscoveredEndpoint(t *testing.T) {
	for _, tc := range []struct {
		name       string
		wantServer int
		bearer     string
	}{
		{name: "default uses first gateway"},
		{name: "explicit endpoint uses its own service key", wantServer: 1},
		{name: "explicit endpoint with delegated identity", wantServer: 1, bearer: "operator-token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests [2]atomic.Int32
			keys := [2]string{"first-key", "second-key"}
			var servers [2]*httptest.Server
			for i := range servers {
				servers[i] = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests[i].Add(1)
					if r.Method != http.MethodPost || r.RequestURI != "/api/v1/device/24f5a207a130/upgrade" {
						t.Errorf("request = %s %s", r.Method, r.RequestURI)
					}
					wantHeaders := map[string][]string{
						"X-API-KEY":       {keys[i]},
						"X-INTERNAL-NAME": {"mango-fms"},
						"Content-Type":    {"application/json"},
						"Authorization":   nil,
					}
					if tc.bearer != "" {
						wantHeaders["Authorization"] = []string{"Bearer " + tc.bearer}
						wantHeaders["X-API-KEY"] = nil
						wantHeaders["X-INTERNAL-NAME"] = nil
					}
					for key, want := range wantHeaders {
						if got := r.Header.Values(key); !reflect.DeepEqual(got, want) {
							t.Errorf("%s header = %q, want %q", key, got, want)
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
				t.Cleanup(servers[i].Close)
			}

			instances := []common.ServiceInstance{
				{Key: keys[0], PrivateEndPoint: servers[0].URL + "///"},
				{Key: keys[1], PrivateEndPoint: servers[1].URL + "//"},
			}
			resolver := gatewayDiscoveryFixture{
				resolverFunc: func(serviceName string) (*common.ServiceInstance, error) {
					if serviceName != "owgw" {
						t.Errorf("discovery service = %q, want owgw", serviceName)
					}
					return &instances[0], nil
				},
				list: func(serviceName string) ([]common.ServiceInstance, error) {
					if serviceName != "owgw" {
						t.Errorf("discovery service = %q, want owgw", serviceName)
					}
					return instances, nil
				},
			}
			client := gatewayClient(t, resolver, servers[0])
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			req := upgradeRequest()
			if tc.wantServer == 1 {
				req.GatewayEndpoint = servers[1].URL + "/"
			}
			var opts []servicerpc.CallOption
			if tc.bearer != "" {
				opts = append(opts, servicerpc.WithBearerToken(tc.bearer))
			}
			result, err := client.SendFirmwareUpgradeCommand(ctx, req, opts...)
			want := owgw.CommandResponse{UUID: upgradeUUID, SerialNumber: "24f5a207a130", Command: "upgrade", Status: owgw.CommandCompleted, Executed: 1796209331}
			if err != nil || result == nil || *result != want {
				t.Fatalf("result = %+v, error = %v, want %+v", result, err, want)
			}
			if requests[tc.wantServer].Load() != 1 || requests[1-tc.wantServer].Load() != 0 {
				t.Fatalf("upgrade requests at first gateway = %d, second gateway = %d, want one at gateway %d", requests[0].Load(), requests[1].Load(), tc.wantServer+1)
			}
		})
	}
}

func TestGatewayRejectsUnroutableUpgradesBeforeDispatch(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		fmt.Fprint(w, completedUpgrade)
	}))
	defer server.Close()
	instance := common.ServiceInstance{Key: "first-key", PrivateEndPoint: server.URL}
	outOfRangePort := common.ServiceInstance{Key: "gateway-key", PrivateEndPoint: "https://gateway.example:65536"}
	missingPort := common.ServiceInstance{Key: "gateway-key", PrivateEndPoint: "https://gateway.example:"}
	zeroPort := common.ServiceInstance{Key: "gateway-key", PrivateEndPoint: "https://gateway.example:0"}
	discoveryError := errors.New("discovery snapshot unavailable")
	for _, tc := range []struct {
		name      string
		endpoint  string
		instances []common.ServiceInstance
		listErr   error
		wantCode  apperror.Code
	}{
		{name: "malformed URL", endpoint: "https://", wantCode: apperror.CodeInvalidInput},
		{name: "non-HTTPS URL", endpoint: strings.Replace(server.URL, "https://", "http://", 1), wantCode: apperror.CodeInvalidInput},
		{name: "out-of-range port", endpoint: outOfRangePort.PrivateEndPoint, instances: []common.ServiceInstance{outOfRangePort}, wantCode: apperror.CodeInvalidInput},
		{name: "empty port", endpoint: missingPort.PrivateEndPoint, instances: []common.ServiceInstance{missingPort}, wantCode: apperror.CodeInvalidInput},
		{name: "zero port", endpoint: zeroPort.PrivateEndPoint, instances: []common.ServiceInstance{zeroPort}, wantCode: apperror.CodeInvalidInput},
		{name: "endpoint absent from discovery", endpoint: server.URL + "/old", instances: []common.ServiceInstance{instance}, wantCode: apperror.CodeNotFound},
		{name: "ambiguous endpoint", endpoint: server.URL, instances: []common.ServiceInstance{instance, {Key: "second-key", PrivateEndPoint: server.URL + "/"}}, wantCode: apperror.CodeConflict},
		{name: "discovery unavailable", endpoint: server.URL, listErr: discoveryError, wantCode: apperror.CodeInternal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resolver := gatewayDiscoveryFixture{
				resolverFunc: discoveredOWGW(t, server.URL),
				list: func(serviceName string) ([]common.ServiceInstance, error) {
					if tc.wantCode == apperror.CodeInvalidInput {
						t.Fatal("invalid endpoint reached service discovery")
					}
					return tc.instances, tc.listErr
				},
			}
			client := gatewayClient(t, resolver, server)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			req := upgradeRequest()
			req.GatewayEndpoint = tc.endpoint
			result, err := client.SendFirmwareUpgradeCommand(ctx, req)
			if result != nil || !errors.Is(err, owgw.ErrGatewayRouting) || apperror.CodeOf(err) != tc.wantCode {
				t.Fatalf("expected a routing error with code %v, got %+v, %v", tc.wantCode, result, err)
			}
			if tc.listErr != nil && !errors.Is(err, tc.listErr) {
				t.Errorf("routing error %v did not preserve discovery error %v", err, tc.listErr)
			}
			if got := requests.Load(); got != 0 {
				t.Fatalf("upgrade requests = %d, want 0", got)
			}
		})
	}
}

func TestGatewayPreservesContextErrorsWhileRouting(t *testing.T) {
	for _, want := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run(want.Error(), func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				fmt.Fprint(w, completedUpgrade)
			}))
			defer server.Close()

			cause := errors.New("upgrade job stopped while selecting a gateway")
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			if want == context.DeadlineExceeded {
				var finish context.CancelFunc
				ctx, finish = context.WithDeadlineCause(ctx, time.Now().Add(-time.Second), cause)
				defer finish()
			}
			resolver := gatewayDiscoveryFixture{
				resolverFunc: discoveredOWGW(t, server.URL),
				list: func(serviceName string) ([]common.ServiceInstance, error) {
					cancel(cause)
					return []common.ServiceInstance{{Key: "gateway-key", PrivateEndPoint: server.URL}}, nil
				},
			}
			client := gatewayClient(t, resolver, server)
			req := upgradeRequest()
			req.GatewayEndpoint = server.URL
			result, err := client.SendFirmwareUpgradeCommand(ctx, req)
			if result != nil || apperror.CodeOf(err) != apperror.CodeTimeout || !errors.Is(err, want) || !errors.Is(err, cause) || errors.Is(err, owgw.ErrGatewayRouting) {
				t.Fatalf("expected %v with caller cause, got %+v, %v", want, result, err)
			}
			if got := requests.Load(); got != 0 {
				t.Fatalf("upgrade requests = %d, want 0", got)
			}
		})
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
	for _, tc := range []struct {
		name       string
		onlineOnly bool
		status     owgw.CommandStatus
	}{
		{name: "legacy", status: owgw.CommandPending},
		{name: "online only", onlineOnly: true, status: owgw.CommandTimedOut},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"UUID":%q,"status":%q,"executed":1796209331,"errorCode":0}`,
				upgradeUUID, tc.status)
			client, requests := gatewayResponse(t, http.StatusOK, body)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			req := upgradeRequest()
			req.OnlineOnly = tc.onlineOnly

			result, err := client.SendFirmwareUpgradeCommand(ctx, req)
			if err != nil || result == nil || result.Status != tc.status || result.UUID != upgradeUUID ||
				result.Executed != 1796209331 || result.ErrorCode != 0 {
				t.Fatalf("expected confirmed send with acknowledgement timeout, got %+v, %v", result, err)
			}
			if got := requests.Load(); got != 1 {
				t.Fatalf("upgrade requests = %d, want 1", got)
			}
		})
	}
}

func TestGatewayRequiresDispatchEvidenceForAcknowledgementTimeout(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "missing UUID", body: `{"status":"timedout","executed":1796209331,"errorCode":0}`},
		{name: "malformed UUID", body: `{"UUID":"not-a-uuid","status":"timedout","executed":1796209331,"errorCode":0}`},
		{name: "UUID without hyphens", body: `{"UUID":"b0107cb284004cc8859a78f57a4c21ea","status":"timedout","executed":1796209331,"errorCode":0}`},
		{name: "zero UUID", body: `{"UUID":"00000000-0000-0000-0000-000000000000","status":"timedout","executed":1796209331,"errorCode":0}`},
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
		{name: "incomplete failure", body: `{"status":"failed"}`},
		{name: "online-only failure missing error code", body: `{"UUID":"b0107cb2-8400-4cc8-859a-78f57a4c21ea","status":"failed","executed":1796209331}`, uuid: upgradeUUID},
		{name: "online-only uncertain zero-code failure", body: `{"UUID":"b0107cb2-8400-4cc8-859a-78f57a4c21ea","status":"failed","executed":1796209331,"errorCode":0}`, uuid: upgradeUUID},
		{name: "incomplete completion", body: `{"UUID":"b0107cb2-8400-4cc8-859a-78f57a4c21ea","status":"completed","errorCode":0}`, uuid: upgradeUUID},
		{name: "completion with malformed UUID", body: `{"UUID":"b0107cb2-8400-4cc8-859a-78f57a4c21eg","status":"completed","executed":1796209331,"errorCode":0}`, uuid: "b0107cb2-8400-4cc8-859a-78f57a4c21eg"},
		{name: "unknown status", body: `{"status":"scheduled"}`},
		{name: "missing command", body: `{"count":1}`},
		{name: "malformed JSON", body: `<html>unexpected gateway response</html>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, status := range []int{http.StatusOK, http.StatusBadRequest} {
				if status == http.StatusBadRequest && tc.name != "incomplete failure" {
					continue
				}
				client, requests := gatewayResponse(t, status, tc.body)
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				result, err := client.SendFirmwareUpgradeCommand(ctx, upgradeRequest())
				var unexpected *owgw.UnexpectedCommandResultError
				if result != nil || !errors.As(err, &unexpected) || unexpected.Result.UUID != tc.uuid {
					t.Fatalf("status %d: expected unexpected result with UUID %q, got %+v, %v", status, tc.uuid, result, err)
				}
				if got := requests.Load(); got != 1 {
					t.Fatalf("status %d: upgrade requests = %d, want 1", status, got)
				}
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
		{name: "maximum unsigned error code", status: http.StatusBadRequest, code: math.MaxUint64, text: "Device rejected the upgrade"},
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
		{name: "firmware signature with whitespace", mutate: func(req *owgw.UpgradeCommandRequest) { req.FirmwareSignature = "bad sig" }},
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

func TestGatewayPropagatesFirmwareSignatureQueryParameter(t *testing.T) {
	for _, tc := range []struct {
		name      string
		signature string
		wantQuery string
	}{
		{name: "omitted when empty", signature: "", wantQuery: ""},
		{name: "encoded in query when set", signature: "sig+/=", wantQuery: "FWsignature=sig%2B%2F%3D"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotQuery string
			var gotBody map[string]any
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotQuery = r.URL.RawQuery
				if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
					t.Error(err)
				}
				fmt.Fprint(w, completedUpgrade)
			}))
			defer server.Close()

			client := gatewayClient(t, discoveredOWGW(t, server.URL), server)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()

			req := upgradeRequest()
			req.FirmwareSignature = tc.signature
			result, err := client.SendFirmwareUpgradeCommand(ctx, req)
			if err != nil || result == nil {
				t.Fatalf("expected completed upgrade, got %+v, %v", result, err)
			}
			if gotQuery != tc.wantQuery {
				t.Fatalf("RawQuery = %q, want %q", gotQuery, tc.wantQuery)
			}
			if _, ok := gotBody["FirmwareSignature"]; ok {
				t.Fatalf("FirmwareSignature leaked into JSON body: %#v", gotBody)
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

func TestGatewayReturnsAnRPCErrorWhenRequesterProvidesNoResponse(t *testing.T) {
	resolver := discoveredOWGW(t, "https://gateway.example")
	requester := requesterFunc(func(context.Context, string, string, map[string]string, []byte) (common.Response, error) {
		return nil, nil
	})
	base, err := common.NewServiceRPCBaseWithDeps(resolver, requester, "mango-fms", nil)
	if err != nil {
		t.Fatal(err)
	}
	client, err := owgw.NewGatewayClient(base)
	if err != nil {
		t.Fatal(err)
	}

	result, err := client.SendFirmwareUpgradeCommand(context.Background(), upgradeRequest())
	var upstream *owgw.HTTPError
	if result != nil || apperror.CodeOf(err) != apperror.CodeInternal || errors.As(err, &upstream) {
		t.Fatalf("expected an RPC failure with unconfirmed delivery, got %+v, %v", result, err)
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
