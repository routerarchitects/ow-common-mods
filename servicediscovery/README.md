# Service Discovery Module

This module provides a robust, Kafka-based service discovery mechanism for Go microservices. It allows services to broadcast their presence, discover other services, and maintain a local implementation of a service registry.

## Features

- **Kafka-based**: Uses Kafka topics for broadcasting `join`, `leave`, and `keep-alive` events.
- **Decentralized**: Each service instance maintains its own local view of the network.
- **Load Balancing Strategies**: Supports `round-robin`, `last-seen`, `latest-version`, and `none` ordering.
- **Failover**: Automatically removes instances that fail to send heartbeats within a configured timeout.

## Installation

```bash
go get github.com/routerarchitects/ow-common-mods/servicediscovery
```

## Usage

### 1. Configuration

Requires Go 1.26.11 or newer. Load `servicediscovery.Config` and `servicediscovery.KafkaConfig` in the application. The latter contains Kafka v0.2.0's typed broker, producer, and consumer configurations.

### 2. Initialization

```go
package main

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/caarlos0/env/v11"
	sd "github.com/routerarchitects/ow-common-mods/servicediscovery"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	var cfg struct {
		Discovery sd.Config
		Kafka     sd.KafkaConfig
	}
	if err := env.Parse(&cfg); err != nil {
		panic(err)
	}

	discovery, err := sd.New(cfg.Discovery, cfg.Kafka, logger)
	if err != nil {
		panic(err)
	}

	ctx := context.Background()
	if err := discovery.Start(ctx); err != nil {
		panic(err)
	}
	defer discovery.Stop(ctx)

	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		inst := discovery.Store().GetServiceInstances("payment-service")
		if inst != nil {
			logger.Info("Selected service", "id", inst.ID, "endpoint", inst.PrivateEndPoint)
		}
	}
}
```

## Environment Variables

| Variable | Description | Default | Required |
|----------|-------------|---------|:--------:|
| `DISCOVERY_TOPIC` | Kafka topic used for discovery events. | - | **Yes** |
| `DISCOVERY_INITIAL_OFFSET` | Where a discovery group starts when it has no committed offsets. Set to `oldest` to replay retained events. | `newest` | No |
| `SERVICE_TYPE` | Name of the service (e.g., `auth-service`). | - | **Yes** |
| `SYSTEM_URI_PRIVATE` | Internal address (`ip:port`) reachable by other services and unique to this replica. | - | **Yes** |
| `SYSTEM_URI_PUBLIC` | External address (`ip:port`) reachable by clients. | - | **Yes** |
| `SYSTEM_INSTANCE_ID` | Stable ID (int64) unique to this replica. Generated randomly if omitted. | - | No |
| `SYSTEM_INSTANCE_KEY` | Stable secret key. Generated randomly if omitted. | - | No |
| `DISCOVERY_KEEPALIVE_INTERVAL` | Heartbeat frequency. | `10s` | No |
| `DISCOVERY_EXPIRY_MULTIPLIER` | Multiplier for timeout calculation (`Interval * Multiplier`). | `2` | No |
| `DISCOVERY_SWEEP_INTERVAL` | How often to sweep for expired instances. | `5s` | No |
| `DISCOVERY_ORDERING` | Strategy for list ordering: `last-seen`, `round-robin`, `latest-version`, `none`. | `last-seen` | No |

`version` is populated from `buildinfo` (`version` + `commit hash` when available, otherwise commit hash).

Set `KAFKA_BROKERS` to a comma-separated broker list. `KAFKA_CLIENT_ID`, `KAFKA_AUTH_*`, `KAFKA_PRODUCER_*`, and `KAFKA_CONSUMER_*` configure broker identity, authentication, and Kafka tuning. Discovery derives its group ID as `<SERVICE_TYPE>-discovery-<instance ID>` and uses `DISCOVERY_INITIAL_OFFSET` for the group's initial offset. Applications migrating an explicit discovery offset should move that value from `KAFKA_CONSUMER_INITIAL_OFFSET` to `DISCOVERY_INITIAL_OFFSET`.

## Ordering Strategies

- **`last-seen`**: Sorts instances by the most recent heartbeat. Useful for active-active where you prefer the freshest instance.
- **`round-robin`**: Rotates the selected instance on every call to `GetServiceInstances`, providing simple client-side load balancing.
- **`latest-version`**: prioritizing instances with the highest semantic version (e.g., traffic shifting during blue-green deployments).
- **`none`**: No ordering. Returned order is not guaranteed (implementation-dependent).

## Store API

- `GetServiceInstances(serviceType)` returns one selected instance according to `DISCOVERY_ORDERING`.
- `GetAllServiceInstances(serviceType)` returns all discovered instances according to `DISCOVERY_ORDERING`.

## Interfaces

- `Service` is the public interface for lifecycle, publishing, identity, and store access.
- `Store` is the public interface for instance lookup methods.
- `New(...)` returns `*Discovery`, which satisfies `Service`.

## Singleton Behavior

- This module is singleton per process.
- Calling `New(...)` more than once without stopping the existing instance returns `ErrSingletonAlreadyCreated`.
- If `Start()` fails, applications are expected to treat that as a fatal startup error for the created singleton instance (do not create another instance as a retry strategy).
