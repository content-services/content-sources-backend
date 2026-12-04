package config

import (
	"fmt"

	"github.com/content-services/content-sources-backend/pkg/kafka"
)

const (
	KafkaClusterClowder   = "clowder"
	KafkaClusterITManaged = "it_managed"
)

// SelectKafkaConfig returns the connection settings for the named Kafka cluster
func SelectKafkaConfig(name string) (kafka.KafkaConfig, error) {
	c := Get()
	switch name {
	case KafkaClusterClowder:
		return c.Kafka, nil
	case KafkaClusterITManaged:
		cfg := c.ITKafka
		if len(cfg.Brokers()) == 0 || cfg.Sasl.Username == "" || cfg.Sasl.Password == "" {
			return kafka.KafkaConfig{}, fmt.Errorf("kafka cluster %q isn't configured", name)
		}
		return cfg, nil
	default:
		return kafka.KafkaConfig{}, fmt.Errorf("unknown kafka cluster %q, expected %q or %q",
			name, KafkaClusterClowder, KafkaClusterITManaged)
	}
}
