// SPDX-License-Identifier: AGPL-3.0 OR LicenseRef-Commercial
// Copyright (c) 2025 Infernet Systems Pvt Ltd
// Portions copyright (c) Telecom Infra Project (TIP), BSD-3-Clause

package servicerpc_test

import (
	"context"
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/routerarchitects/ow-common-mods/servicerpc"
	"github.com/routerarchitects/ow-common-mods/servicerpc/common"
	"github.com/routerarchitects/ow-common-mods/servicerpc/owprov"
	"github.com/routerarchitects/ra-common-mods/apperror"
)

func TestProvisioningLive(t *testing.T) {
	client := liveProvisioningClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	t.Run("rejected bearer", func(t *testing.T) {
		_, err := client.CountInventory(ctx, servicerpc.WithBearerToken("invalid-integration-test-token"))
		var reply *owprov.HTTPError
		if !errors.As(err, &reply) || (reply.StatusCode != http.StatusUnauthorized && reply.StatusCode != http.StatusForbidden) {
			t.Fatalf("invalid bearer: expected HTTP 401 or 403, got %v", err)
		}
	})

	t.Run("service inventory", func(t *testing.T) {
		want := strings.Fields(liveSetting(t, "OWPROV_LIVE_SERIALS"))
		if len(want) < 2 {
			t.Fatal("OWPROV_LIVE_SERIALS must contain at least two sorted fixture serials")
		}
		count, err := client.CountInventory(ctx)
		if err != nil || count != int64(len(want)) {
			t.Fatalf("service count = %d, %v, want %d", count, err, len(want))
		}
		bootstrap := liveDeltaSerials(t, ctx, client, 0, want)
		watermark := bootstrap[len(bootstrap)-1].Modified
		if watermark <= 0 || bootstrap[0].Modified >= watermark {
			t.Fatal("fixture must place the first serial below the positive modification time of the last serial")
		}
		var delta []string
		for _, record := range bootstrap {
			if record.Modified >= watermark {
				delta = append(delta, record.SerialNumber)
			}
		}
		liveDeltaSerials(t, ctx, client, watermark, delta)
		row, err := client.GetInventory(ctx, want[0])
		if err != nil || row.SerialNumber != want[0] {
			t.Fatalf("existing registration lookup = %q, %v", row.SerialNumber, err)
		}
		_, err = client.GetInventory(ctx, liveSetting(t, "OWPROV_LIVE_MISSING_SERIAL"))
		var reply *owprov.HTTPError
		if !errors.As(err, &reply) || reply.StatusCode != http.StatusNotFound || apperror.CodeOf(err) != apperror.CodeNotFound {
			t.Fatalf("absent registration: expected HTTP 404 and CodeNotFound, got %v", err)
		}
	})

	t.Run("scoped bearer", func(t *testing.T) {
		want := strings.Fields(liveSetting(t, "OWPROV_LIVE_SCOPED_SERIALS"))
		all := strings.Fields(liveSetting(t, "OWPROV_LIVE_SERIALS"))
		if len(want) == 0 || len(want) >= len(all) {
			t.Fatal("scoped fixture must contain a nonempty subset of the service inventory")
		}
		opts := []common.CallOption{servicerpc.WithBearerToken(liveSetting(t, "OWPROV_LIVE_SCOPED_TOKEN"))}
		count, err := client.CountInventory(ctx, opts...)
		if err != nil || count != int64(len(want)) {
			t.Fatalf("scoped count = %d, %v, want %d", count, err, len(want))
		}
		liveDeltaSerials(t, ctx, client, 0, want, opts...)
	})

	t.Run("empty scope bearer", func(t *testing.T) {
		opts := []common.CallOption{servicerpc.WithBearerToken(liveSetting(t, "OWPROV_LIVE_EMPTY_SCOPE_TOKEN"))}
		count, err := client.CountInventory(ctx, opts...)
		if err != nil || count != 0 {
			t.Fatalf("empty scope count = %d, %v, want 0", count, err)
		}
		liveDeltaSerials(t, ctx, client, 0, nil, opts...)
	})
}

func TestProvisioningLiveDatabaseFailure(t *testing.T) {
	if os.Getenv("OWPROV_LIVE_DB_FAILURE") != "1" {
		t.Skip("requires an isolated OWPROV fixture with failed inventory, venue, and entity reads")
	}
	client := liveProvisioningClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	serial := liveSetting(t, "OWPROV_LIVE_FAILURE_SERIAL")
	venue := liveSetting(t, "OWPROV_LIVE_FAILURE_VENUE")
	entity := liveSetting(t, "OWPROV_LIVE_FAILURE_ENTITY")

	for _, tc := range []struct {
		name string
		call func() error
	}{
		{"count", func() error { _, err := client.CountInventory(ctx); return err }},
		{"offset list", func() error { _, err := client.ListInventory(ctx, 0, 1); return err }},
		{"delta bootstrap", func() error { _, err := client.ListInventoryDelta(ctx, "", 0, 1); return err }},
		{"inventory lookup", func() error { _, err := client.GetInventory(ctx, serial); return err }},
		{"venue lookup", func() error { _, err := client.GetVenue(ctx, venue); return err }},
		{"entity lookup", func() error { _, err := client.GetEntity(ctx, entity); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			var reply *owprov.HTTPError
			if !errors.As(err, &reply) || (reply.StatusCode != http.StatusInternalServerError && reply.StatusCode != http.StatusServiceUnavailable) || apperror.CodeOf(err) != apperror.CodeInternal {
				t.Fatalf("failed query: expected HTTP 500 or 503 and CodeInternal, got %v", err)
			}
		})
	}
}

func liveProvisioningClient(t *testing.T) *owprov.ProvisioningClient {
	t.Helper()
	endpoint := os.Getenv("OWPROV_LIVE_URL")
	if endpoint == "" {
		t.Skip("OWPROV_LIVE_URL is not set")
	}
	key := liveSetting(t, "OWPROV_LIVE_API_KEY")
	requester, err := common.NewFiberRequester(os.Getenv("OWPROV_LIVE_CA"))
	if err != nil {
		t.Fatal(err)
	}
	resolver := resolverFunc(func(string) (*common.ServiceInstance, error) {
		return &common.ServiceInstance{Key: key, PrivateEndPoint: endpoint}, nil
	})
	client, err := provisioningClient(t, resolver, requester).Pin()
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func liveSetting(t *testing.T, name string) string {
	t.Helper()
	value := os.Getenv(name)
	if value == "" {
		t.Fatalf("%s is required", name)
	}
	return value
}

func liveDeltaSerials(t *testing.T, ctx context.Context, client *owprov.ProvisioningClient, watermark int64, want []string, opts ...common.CallOption) []owprov.InventoryRecord {
	t.Helper()
	var records []owprov.InventoryRecord
	var serials []string
	var after string
	for range len(want) + 1 {
		page, err := client.ListInventoryDelta(ctx, after, watermark, 1, opts...)
		if err != nil || page == nil || len(page) > 1 {
			t.Fatalf("delta page after %q at watermark %d: len=%d, err=%v", after, watermark, len(page), err)
		}
		if len(page) == 0 {
			if !slices.Equal(serials, want) {
				t.Fatalf("delta serials at watermark %d = %v, want %v", watermark, serials, want)
			}
			return records
		}
		records = append(records, page[0])
		after = page[0].SerialNumber
		serials = append(serials, after)
	}
	t.Fatalf("delta scan at watermark %d did not terminate after %d records", watermark, len(want))
	return nil
}
