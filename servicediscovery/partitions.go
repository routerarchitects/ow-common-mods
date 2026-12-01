package servicediscovery

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"os"
	"strings"
	"time"

	"github.com/IBM/sarama"
	"github.com/routerarchitects/ra-common-mods/kafka"
)

const partitionMetadataInterval = 5 * time.Second

// Kafka v0.2.0 exposes the assigned claims, so use a metadata client to learn
// the total partition count for the same topic and broker credentials.
func (d *Discovery) monitorPartitions(ctx context.Context) {
	var client sarama.Client
	defer func() {
		if client != nil {
			_ = client.Close()
		}
	}()

	ticker := time.NewTicker(partitionMetadataInterval)
	defer ticker.Stop()
	var previousError string
	for ctx.Err() == nil {
		var err error
		if client == nil {
			client, err = newPartitionMetadataClient(ctx, d.kcfg.Broker)
		}
		var count int
		if err == nil {
			count, err = topicPartitionCount(client, d.dcfg.Topic)
		}
		if ctx.Err() != nil {
			return
		}
		d.recordPartitionMetadata(count, err)
		h := d.Health()
		if h.PartitionError != previousError {
			if h.PartitionError != "" {
				d.log.WarnContext(ctx, "discovery partition coverage unavailable",
					"error_code", h.PartitionError, "topic_partitions", h.TopicPartitions,
					"assigned_partitions", h.Consumer.AssignedClaims)
			} else if h.Consumer.Ready {
				d.log.InfoContext(ctx, "discovery partition coverage restored",
					"topic_partitions", h.TopicPartitions, "assigned_partitions", h.Consumer.AssignedClaims)
			}
			previousError = h.PartitionError
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func topicPartitionCount(client sarama.Client, topic string) (int, error) {
	if err := client.RefreshMetadata(topic); err != nil {
		return 0, err
	}
	partitions, err := client.Partitions(topic)
	if err != nil {
		return 0, err
	}
	if len(partitions) == 0 {
		return 0, sarama.ErrUnknownTopicOrPartition
	}
	return len(partitions), nil
}

func (d *Discovery) recordPartitionMetadata(count int, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err != nil {
		d.status.PartitionError = "metadata_" + kafkaErrorCode(err)
		return
	}
	d.status.TopicPartitions = count
	d.status.PartitionError = ""
}

func newPartitionMetadataClient(ctx context.Context, cfg kafka.BrokerConfig) (sarama.Client, error) {
	sc, err := partitionMetadataConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	brokers := make([]string, len(cfg.Brokers))
	for i, broker := range cfg.Brokers {
		brokers[i] = strings.TrimSpace(broker)
	}
	return sarama.NewClient(brokers, sc)
}

func partitionMetadataConfig(ctx context.Context, cfg kafka.BrokerConfig) (*sarama.Config, error) {
	sc := sarama.NewConfig()
	sc.ClientID = cfg.ClientID
	sc.Metadata.Full = false
	sc.Metadata.RefreshFrequency = 0
	sc.Metadata.Retry.Max = 0
	sc.Metadata.AllowAutoTopicCreation = false
	if cfg.DialTimeout > 0 {
		sc.Net.DialTimeout = cfg.DialTimeout
	}
	if cfg.ReadTimeout > 0 {
		sc.Net.ReadTimeout = cfg.ReadTimeout
	}
	if cfg.WriteTimeout > 0 {
		sc.Net.WriteTimeout = cfg.WriteTimeout
	}
	sc.Net.Proxy.Enable = true
	sc.Net.Proxy.Dialer = &partitionMetadataDialer{
		ctx: ctx, dialer: net.Dialer{Timeout: sc.Net.DialTimeout, KeepAlive: sc.Net.KeepAlive},
	}

	if auth := cfg.Auth.TLS; auth.Enabled {
		tc := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: auth.InsecureSkipVerify}
		if strings.TrimSpace(auth.CertFile) != "" {
			cert, err := tls.LoadX509KeyPair(auth.CertFile, auth.KeyFile)
			if err != nil {
				return nil, err
			}
			tc.Certificates = []tls.Certificate{cert}
		}
		if strings.TrimSpace(auth.CAFile) != "" {
			pem, err := os.ReadFile(auth.CAFile)
			if err != nil {
				return nil, err
			}
			tc.RootCAs = x509.NewCertPool()
			if !tc.RootCAs.AppendCertsFromPEM(pem) {
				return nil, errors.New("invalid Kafka CA certificate")
			}
		}
		sc.Net.TLS.Enable, sc.Net.TLS.Config = true, tc
	}
	if auth := cfg.Auth.SASL; auth.Enabled {
		sc.Net.SASL.Enable = true
		sc.Net.SASL.User, sc.Net.SASL.Password = auth.Username, auth.Password
		sc.Net.SASL.Mechanism = sarama.SASLMechanism(auth.Mechanism)
		switch sc.Net.SASL.Mechanism {
		case sarama.SASLTypeSCRAMSHA256:
			sc.Net.SASL.SCRAMClientGeneratorFunc = func() sarama.SCRAMClient {
				return &kafka.XDGSCRAMClient{HashGeneratorFcn: kafka.SHA256}
			}
		case sarama.SASLTypeSCRAMSHA512:
			sc.Net.SASL.SCRAMClientGeneratorFunc = func() sarama.SCRAMClient {
				return &kafka.XDGSCRAMClient{HashGeneratorFcn: kafka.SHA512}
			}
		}
	}
	return sc, nil
}

type partitionMetadataDialer struct {
	ctx    context.Context
	dialer net.Dialer
}

func (d *partitionMetadataDialer) Dial(network, address string) (net.Conn, error) {
	conn, err := d.dialer.DialContext(d.ctx, network, address)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(d.ctx, func() { _ = conn.Close() })
	return &partitionMetadataConn{Conn: conn, stop: stop}, nil
}

type partitionMetadataConn struct {
	net.Conn
	stop func() bool
}

func (c *partitionMetadataConn) Close() error {
	c.stop()
	return c.Conn.Close()
}
