package kafka

import (
	"testing"

	"github.com/IBM/sarama"
	clowder "github.com/redhatinsights/app-common-go/pkg/api/v1"
	"github.com/stretchr/testify/assert"
)

func TestNewKafkaConsumer_NoBrokers(t *testing.T) {
	consumer, err := NewKafkaConsumer([]string{}, "test-group", sarama.NewConfig())
	assert.ErrorContains(t, err, "no brokers configured")
	assert.Nil(t, consumer)
}

func TestConsumerTopicNames(t *testing.T) {
	previous := TopicTranslationConfig
	t.Cleanup(func() { TopicTranslationConfig = previous })

	TopicTranslationConfig = NewTopicTranslationWithClowder(&clowder.AppConfig{
		Kafka: &clowder.KafkaConfig{
			Topics: []clowder.TopicConfig{
				{RequestedName: "copr.build.events", Name: "platform-tmp-12345"},
			},
		},
	})

	topics := []string{"copr.build.events", "not.in.the.clowdapp"}

	t.Run("translates by default", func(t *testing.T) {
		assert.Equal(t,
			[]string{"platform-tmp-12345", "not.in.the.clowdapp"},
			(&Consumer{}).topicNames(topics))
	})

	t.Run("passes names through when translation is off", func(t *testing.T) {
		assert.Equal(t, topics, (&Consumer{skipTopicTranslation: true}).topicNames(topics))
	})
}

func TestWithoutTopicTranslation(t *testing.T) {
	consumer := &Consumer{}
	assert.False(t, consumer.skipTopicTranslation)

	WithoutTopicTranslation()(consumer)
	assert.True(t, consumer.skipTopicTranslation)
}
