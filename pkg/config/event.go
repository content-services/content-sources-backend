package config

import (
	"fmt"
	"os"
	"strings"

	"github.com/IBM/sarama"
	"github.com/cloudevents/sdk-go/protocol/kafka_sarama/v2"
	"github.com/cloudevents/sdk-go/v2"
	"github.com/content-services/content-sources-backend/pkg/kafka"
	clowder "github.com/redhatinsights/app-common-go/pkg/api/v1"
	"github.com/rs/zerolog/log"
	"github.com/spf13/viper"
)

func addEventConfigDefaults(options *viper.Viper) {
	options.SetDefault("kafka.timeout", 10000)
	options.SetDefault("kafka.group.id", "content-sources")
	options.SetDefault("kafka.auto.offset.reset", "latest")
	options.SetDefault("kafka.auto.commit.interval.ms", 5000)
	options.SetDefault("kafka.request.required.acks", -1) // -1 == "all"
	options.SetDefault("kafka.message.send.max.retries", 15)
	options.SetDefault("kafka.retry.backoff.ms", 100)
	options.SetDefault("kafka.consumer.retry.backoff.ms", 2000)

	options.SetDefault("it_kafka.bootstrap.servers", "")
	options.SetDefault("it_kafka.sasl.username", "")
	options.SetDefault("it_kafka.sasl.password", "")
	options.SetDefault("it_kafka.sasl.mechanism", "SCRAM-SHA-512")
	options.SetDefault("it_kafka.sasl.protocol", "SASL_SSL")
	options.SetDefault("it_kafka.capath", "")
	options.SetDefault("it_kafka.auto.offset.reset", "latest")
	options.SetDefault("it_kafka.consumer.retry.backoff.ms", 2000)

	if clowder.IsClowderEnabled() {
		cfg := clowder.LoadedConfig
		kafka.TopicTranslationConfig = kafka.NewTopicTranslationWithClowder(cfg)
		options.SetDefault("kafka.bootstrap.servers", strings.Join(clowder.KafkaServers, ","))

		// Prepare topics
		topics := []string{}
		for _, value := range clowder.KafkaTopics {
			if strings.Contains(value.Name, "content-sources") {
				topics = append(topics, value.Name)
			}
		}
		options.SetDefault("kafka.topics", strings.Join(topics, ","))

		if cfg != nil && cfg.Kafka != nil && cfg.Kafka.Brokers != nil && len(cfg.Kafka.Brokers) > 0 {
			if cfg.Kafka.Brokers[0].Cacert != nil {
				// This method is writing only the first CA but if
				// that behavior changes in the future, nothing will
				// be changed here
				caPath, err := cfg.KafkaCa(cfg.Kafka.Brokers...)
				if err != nil {
					panic("Kafka CA failed to write")
				}
				options.Set("kafka.capath", caPath)
			}

			broker := cfg.Kafka.Brokers[0]
			if broker.Authtype != nil {
				options.Set("kafka.sasl.username", *broker.Sasl.Username)
				options.Set("kafka.sasl.password", *broker.Sasl.Password)
				options.Set("kafka.sasl.mechanism", *broker.Sasl.SaslMechanism)
				if broker.SecurityProtocol != nil {
					options.Set("kafka.sasl.protocol", *broker.SecurityProtocol)
				}
			}
		}
	} else {
		// If clowder is not present, set defaults to local configuration
		kafka.TopicTranslationConfig = kafka.NewTopicTranslationWithClowder(nil)
		options.SetDefault("kafka.bootstrap.servers", readEnv("KAFKA_BOOTSTRAP_SERVERS", ""))
	}
}

func readEnv(key string, def string) string {
	value, ok := os.LookupEnv(key)
	if !ok {
		value = def
	}
	return value
}

// SetupCloudEventsKafkaClient create the cloud event kafka client that will send event to the given kafka topic
func SetupCloudEventsKafkaClient(topic string) (v2.Client, error) {
	kafkaServers := strings.Split(LoadedConfig.Kafka.Bootstrap.Servers, ",")
	saramaConfig, err := GetSaramaConfig()
	if err != nil {
		return nil, fmt.Errorf("error getting sarama config: %w", err)
	}

	topicTranslator := kafka.NewTopicTranslationWithClowder(clowder.LoadedConfig)
	mappedTopicName := topicTranslator.GetReal(topic)

	if mappedTopicName == "" {
		mappedTopicName = topic
	}

	protocol, err := kafka_sarama.NewSender(kafkaServers, saramaConfig, mappedTopicName)
	if err != nil {
		return nil, fmt.Errorf("failed to create kafka_sarama protocol: %w", err)
	}

	c, err := v2.NewClient(protocol, v2.WithTimeNow(), v2.WithUUIDs())
	if err != nil {
		return nil, fmt.Errorf("failed to create cloud event client: %w", err)
	}
	return c, nil
}

// SetupTemplateEvents creates the cloud event kafka client for sending event to the patch service
func SetupTemplateEvents() {
	if LoadedConfig.Options.TemplateEventTopic == "" {
		return
	}

	if len(LoadedConfig.Kafka.Bootstrap.Servers) == 0 {
		log.Warn().Msg("SetupTemplateEvents: clowder.KafkaServers and configured broker was empty")
		return
	}

	client, err := SetupCloudEventsKafkaClient(LoadedConfig.Options.TemplateEventTopic)
	if err != nil {
		log.Error().Err(err).Msg("SetupTemplateEvents failed")
		return
	}
	LoadedConfig.TemplateEventClient = client
}

// SetupLightwellAdvisoryCreatedEvent creates the cloud event kafka client for sending events to the jfrog integration
func SetupLightwellAdvisoryCreatedEvent() {
	if LoadedConfig.Options.LightwellBridgeTopic == "" {
		return
	}

	if len(LoadedConfig.Kafka.Bootstrap.Servers) == 0 {
		log.Warn().Msg("SetupTemplateEvents: clowder.KafkaServers and configured broker was empty")
		return
	}

	client, err := SetupCloudEventsKafkaClient(LoadedConfig.Options.LightwellBridgeTopic)
	if err != nil {
		log.Error().Err(err).Msg("SetupCloudEventsKafkaClient failed")
		return
	}
	LoadedConfig.LightwellAdvisoryCreatedClient = client
}

type NotificationsKafkaProducer struct {
	Producer sarama.SyncProducer
	Topic    string
}

// SetupNotifications creates a Sarama SyncProducer for sending notification
// Action messages to the notifications ingress topic.
func SetupNotifications() {
	if !LoadedConfig.Options.EnableNotifications &&
		!LoadedConfig.Features.LightwellNotifications.Enabled {
		return
	}

	if len(LoadedConfig.Kafka.Bootstrap.Servers) == 0 {
		log.Warn().Msg("SetupNotifications: clowder.KafkaServers and configured broker was empty")
		return
	}

	kafkaServers := strings.Split(LoadedConfig.Kafka.Bootstrap.Servers, ",")
	saramaConfig, err := GetSaramaConfig()
	if err != nil {
		log.Error().Err(err).Msg("SetupNotifications: error getting sarama config")
		return
	}
	saramaConfig.Producer.Return.Successes = true

	topicTranslator := kafka.NewTopicTranslationWithClowder(clowder.LoadedConfig)
	mappedTopic := topicTranslator.GetReal(LoadedConfig.Options.NotificationsTopic)
	if mappedTopic == "" {
		mappedTopic = LoadedConfig.Options.NotificationsTopic
	}

	producer, err := sarama.NewSyncProducer(kafkaServers, saramaConfig)
	if err != nil {
		log.Error().Err(err).Msg("SetupNotifications: failed to create Sarama SyncProducer")
		return
	}

	LoadedConfig.NotificationsProducer = &NotificationsKafkaProducer{
		Producer: producer,
		Topic:    mappedTopic,
	}
}

func GetSaramaConfig() (*sarama.Config, error) {
	return kafka.NewSaramaConfig(LoadedConfig.Kafka)
}
