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

Use Go 1.26.11 or newer. Load `servicediscovery.Config` and `servicediscovery.KafkaConfig` in the application, then pass them to `New`. The [runnable example](examples/example.go) loads configuration from the environment, watches discovery health, and shuts down on a signal or terminal failure.

## Health and recovery

- `Start(ctx)` initializes the Kafka clients and launches the discovery loops. Use `Health().Ready` for application readiness. It requires an assignment covering every partition and a recent acknowledged announcement, with no subsequent publish error. Peers become discoverable as their join or keep-alive events arrive.
- A join or keep-alive advertises that the instance is alive and publishing. Announcements continue during transient consumer outages and rebalances. Apps should check their own dependencies before accepting traffic. Direct RPC callers may bypass a readiness-aware load balancer, so a dependency-sensitive endpoint should return an unavailable response while it cannot serve requests.
- Discovery refreshes the topic partition count every five seconds using the configured Kafka broker credentials. Those credentials need to be able to describe the discovery topic. If metadata is unavailable or a replica receives a partial assignment, discovery becomes unready. Compare `Health().TopicPartitions` with `Health().Consumer.AssignedClaims` and check `Health().PartitionError`. A mismatch can indicate two replicas using the same instance ID.
- Discovery retries temporary publish failures, such as timeouts or broker outages, at the heartbeat interval. Readiness recovers after the next acknowledged announcement. Known permanent failures, such as denied writes or a closed producer, stop discovery. Other publish errors continue to retry and report a safe diagnostic.
- A terminal consumer or publisher failure makes discovery unready, stops announcements, clears the registry, and attempts to publish leave before closing the producer. Watch `Done()` for completed cleanup and use `Health().Failure` for the operation, safe error code, and timestamp. After `Done()`, an application can create a fresh discovery instance or let its supervisor restart the process.
- Canceling the parent context or calling `Stop(ctx)` initiates the same graceful cleanup. The shutdown context bounds how long the caller waits. An in-flight synchronous Kafka send can continue until its transport and retry budget expires, so configure those timeouts to fit the application's shutdown window.
- The module adds service type, instance ID, topic, and consumer group to its operational logs. Join, leave, and lifecycle transitions are logged at Info, heartbeat and expiry details at Debug, recoverable publishing and cleanup errors at Warn, and terminal failures at Error. Use the safe health diagnostics for monitoring and shared logs.

## Environment Variables

| Variable | Description | Default | Required |
|----------|-------------|---------|:--------:|
| `DISCOVERY_TOPIC` | Kafka topic used for discovery events. | - | **Yes** |
| `DISCOVERY_INITIAL_OFFSET` | Where a discovery group starts when it has no committed offsets. Set to `oldest` to replay retained events. | `newest` | No |
| `SERVICE_TYPE` | Name of the service (e.g., `auth-service`). | - | **Yes** |
| `SYSTEM_URI_PRIVATE` | Internal `host:port` or HTTP(S) URL reachable by other services and unique to this replica. | - | **Yes** |
| `SYSTEM_URI_PUBLIC` | External `host:port` or HTTP(S) URL reachable by clients. | - | **Yes** |
| `SYSTEM_INSTANCE_ID` | Stable ID (int64) unique to this replica. Generated randomly if omitted. | - | No |
| `SYSTEM_INSTANCE_KEY` | Stable secret key. Defaults to the SHA-256 digest of the public endpoint. | - | No |
| `DISCOVERY_KEEPALIVE_INTERVAL` | Heartbeat frequency. | `10s` | No |
| `DISCOVERY_EXPIRY_MULTIPLIER` | Multiplier for timeout calculation (`Interval * Multiplier`). | `2` | No |
| `DISCOVERY_SWEEP_INTERVAL` | How often to sweep for expired instances. | `5s` | No |
| `DISCOVERY_ORDERING` | Strategy for list ordering: `last-seen`, `round-robin`, `latest-version`, `none`. | `last-seen` | No |

`version` is populated from `buildinfo` (`version` + `commit hash` when available, otherwise commit hash).

Set `KAFKA_BROKERS` to a comma-separated broker list. Broker client ID and authentication use `KAFKA_CLIENT_ID` and `KAFKA_AUTH_*`. Producer and consumer tuning use `KAFKA_PRODUCER_*` and `KAFKA_CONSUMER_*`. [Kafka configuration](https://github.com/routerarchitects/ra-common-mods/blob/kafka/v0.2.0/kafka/config.go)

## Migrating to Kafka v0.2.0

- Replace `kafka.Config` in callers with `servicediscovery.KafkaConfig`. For programmatic configuration, use `servicediscovery.DefaultProducerConfig()` with Kafka's default broker and consumer config constructors.
- Discovery owns the group ID `<SERVICE_TYPE>-discovery-<instance ID>`. Each replica needs a distinct private endpoint and, if configured explicitly, a distinct instance ID. Keep discovery groups separate from shared inventory groups.
- Move any explicit `KAFKA_CONSUMER_INITIAL_OFFSET` setting for discovery to `DISCOVERY_INITIAL_OFFSET`. New groups default to `newest`. A reused group continues from its committed offsets.
- Discovery uses the Kafka record timestamp for joins and keep-alives. It ignores announcements older than the registry expiry window, records without a timestamp, and timestamps more than two seconds ahead of the local clock. It clamps smaller future offsets to the local time. Keep producer, broker, and consumer clocks synchronized. Leave events still remove matching peers when consumed.
- Discovery defaults to `KAFKA_PRODUCER_REQUIRED_ACKS=1` and `KAFKA_PRODUCER_IDEMPOTENT=false`. Leader acknowledgement is sufficient because keep-alives restore registration after a lost announcement and stale instances expire if a leave is lost. Deployments that need stronger durability can set `KAFKA_PRODUCER_REQUIRED_ACKS=-1` to wait for all in-sync replicas and can also enable idempotency in that mode. Leader acknowledgement requires idempotency disabled.
- `KAFKA_PRODUCER_PARTITIONER=hash` is required. The private endpoint remains the Kafka record key, and discovery serializes its writes so an instance's join, keep-alive, and leave stay ordered within the same partition. Keep the topic's partition count stable during a rollout to avoid remapping active keys.
- Advertise endpoints without credentials, query strings, or fragments. Discovery validates the topic name, endpoints, and registry expiry settings before connecting to Kafka.

## Consumer group retention

When `SYSTEM_INSTANCE_ID` is omitted, each restart creates a new discovery group. Kafka retains committed offsets for empty groups according to its `offsets.retention.minutes` setting. Use `kafka-consumer-groups.sh --list` and `--describe` to check for inactive `<SERVICE_TYPE>-discovery-*` groups after restart loops or large rollouts. [Kafka broker configuration](https://kafka.apache.org/37/configuration/broker-configs/#brokerconfigs_offsets.retention.minutes)

Use a stable, unique `SYSTEM_INSTANCE_ID` for deployments with fixed replica slots. Make sure two running processes never share a slot during rollout. Stable groups reuse their committed offsets, and discovery filters expired announcements when it resumes. Random IDs suit interchangeable replicas without fixed slots.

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

A discovery instance runs once. `New` returns `ErrSingletonAlreadyCreated` while an instance owns the singleton. Shutdown or failed startup releases it after client cleanup, and `Done()` signals that a replacement can be created. Repeated or concurrent `Stop` calls wait for the same cleanup.

## Tests

Run the unit and race tests from the module directory.

```bash
go test -race ./...
```

Set `KAFKA_TEST_BROKERS` to run the integration tests with a broker that permits test topic creation and deletion and consumer group offset commits. The tests verify registration, leave, and expiry across three partitions, show that duplicate instance IDs make both replicas unready, and check that a replica ignores expired records when resuming from a committed offset. [Local Kafka setup](https://github.com/routerarchitects/ra-common-mods/blob/kafka/v0.2.0/kafka/README.md#local-integration-testing)

```bash
KAFKA_TEST_BROKERS=localhost:19092 go test -race -tags integration ./...
```
