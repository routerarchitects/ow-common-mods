package main

import (
	"maps"
	"testing"

	"github.com/caarlos0/env/v11"
	"github.com/routerarchitects/ow-common-mods/servicediscovery"
)

func TestProducerSettingsFromEnvironment(t *testing.T) {
	for _, tc := range []struct {
		name       string
		settings   map[string]string
		acks       int16
		idempotent bool
	}{
		{name: "discovery defaults", acks: 1},
		{name: "all in-sync replicas", settings: map[string]string{"KAFKA_PRODUCER_REQUIRED_ACKS": "-1"}, acks: -1},
		{name: "all in-sync replicas with idempotency", settings: map[string]string{
			"KAFKA_PRODUCER_REQUIRED_ACKS": "-1",
			"KAFKA_PRODUCER_IDEMPOTENT":    "true",
		}, acks: -1, idempotent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			values := map[string]string{
				"DISCOVERY_TOPIC":    "service_events",
				"SERVICE_NAME":       "discovery-example",
				"SERVICE_TYPE":       "example",
				"SERVICE_VERSION":    "test",
				"SYSTEM_URI_PRIVATE": "localhost:17004",
				"SYSTEM_URI_PUBLIC":  "localhost:16004",
			}
			maps.Copy(values, tc.settings)
			var cfg Config
			if err := env.ParseWithOptions(&cfg, env.Options{Environment: values}); err != nil {
				t.Fatal(err)
			}
			want := servicediscovery.DefaultProducerConfig()
			want.RequiredAcks = tc.acks
			want.Idempotent = tc.idempotent
			if got := cfg.Kafka.Producer; got != want {
				t.Fatalf("producer config = %+v, want %+v", got, want)
			}
		})
	}
}
