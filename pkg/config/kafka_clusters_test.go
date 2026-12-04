package config

import (
	"strings"
	"testing"

	"github.com/content-services/content-sources-backend/pkg/kafka"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// itKafkaConfig returns a fully configured it_managed cluster, which individual cases degrade.
func itKafkaConfig() kafka.KafkaConfig {
	var c kafka.KafkaConfig
	c.Bootstrap.Servers = "it-broker-1:9096,it-broker-2:9096"
	c.Sasl.Username = "content-sources"
	c.Sasl.Password = "somepassword"
	c.Sasl.Mechanism = "SCRAM-SHA-512"
	c.Sasl.Protocol = "SASL_SSL"
	return c
}

func clowderKafkaConfig() kafka.KafkaConfig {
	var c kafka.KafkaConfig
	c.Bootstrap.Servers = "localhost:9092"
	c.Group.Id = "content-sources"
	return c
}

func TestKafkaClusterConfig(t *testing.T) {
	noServers := itKafkaConfig()
	noServers.Bootstrap.Servers = ""

	blankServers := itKafkaConfig()
	blankServers.Bootstrap.Servers = "  , ,"

	noUsername := itKafkaConfig()
	noUsername.Sasl.Username = ""

	noPassword := itKafkaConfig()
	noPassword.Sasl.Password = ""

	tests := []struct {
		name        string
		cluster     string
		itKafka     kafka.KafkaConfig
		want        kafka.KafkaConfig
		wantErrPart string
	}{
		{
			name:    "clowder returns the clowder config",
			cluster: KafkaClusterClowder,
			itKafka: itKafkaConfig(),
			want:    clowderKafkaConfig(),
		},
		{
			name:    "it_managed fully configured",
			cluster: KafkaClusterITManaged,
			itKafka: itKafkaConfig(),
			want:    itKafkaConfig(),
		},
		{
			name:        "it_managed without servers",
			cluster:     KafkaClusterITManaged,
			itKafka:     noServers,
			wantErrPart: "isn't configured",
		},
		{
			// Brokers() trims and drops empties, so this is as unconfigured as "".
			name:        "it_managed with only whitespace servers",
			cluster:     KafkaClusterITManaged,
			itKafka:     blankServers,
			wantErrPart: "isn't configured",
		},
		{
			name:        "it_managed without username",
			cluster:     KafkaClusterITManaged,
			itKafka:     noUsername,
			wantErrPart: "isn't configured",
		},
		{
			name:        "it_managed without password",
			cluster:     KafkaClusterITManaged,
			itKafka:     noPassword,
			wantErrPart: "isn't configured",
		},
		{
			name:        "hyphenated typo is not a cluster",
			cluster:     "it-managed",
			itKafka:     itKafkaConfig(),
			wantErrPart: "unknown kafka cluster",
		},
		{
			name:        "empty name is not a cluster",
			cluster:     "",
			itKafka:     itKafkaConfig(),
			wantErrPart: "unknown kafka cluster",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Set up global config for this test case
			oldKafka := LoadedConfig.Kafka
			oldITKafka := LoadedConfig.ITKafka
			oldLoaded := LoadedConfig.Loaded
			defer func() {
				LoadedConfig.Kafka = oldKafka
				LoadedConfig.ITKafka = oldITKafka
				LoadedConfig.Loaded = oldLoaded
			}()

			LoadedConfig.Loaded = true
			LoadedConfig.Kafka = clowderKafkaConfig()
			LoadedConfig.ITKafka = tt.itKafka

			got, err := SelectKafkaConfig(tt.cluster)

			if tt.wantErrPart != "" {
				assert.ErrorContains(t, err, tt.wantErrPart)
				assert.Equal(t, kafka.KafkaConfig{}, got, "a failed lookup must not leak a partial config")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// The selector returns by value so a caller can't corrupt the loaded configuration. Go gives us
// this for free; the test exists so nobody "optimises" the signature into returning a pointer.
func TestKafkaClusterConfigReturnsCopy(t *testing.T) {
	// Set up global config for this test
	oldKafka := LoadedConfig.Kafka
	oldITKafka := LoadedConfig.ITKafka
	oldLoaded := LoadedConfig.Loaded
	defer func() {
		LoadedConfig.Kafka = oldKafka
		LoadedConfig.ITKafka = oldITKafka
		LoadedConfig.Loaded = oldLoaded
	}()

	LoadedConfig.Loaded = true
	LoadedConfig.Kafka = clowderKafkaConfig()
	LoadedConfig.ITKafka = itKafkaConfig()

	first, err := SelectKafkaConfig(KafkaClusterITManaged)
	require.NoError(t, err)
	first.Sasl.Password = "mutated"
	first.Bootstrap.Servers = "mutated:9092"

	second, err := SelectKafkaConfig(KafkaClusterITManaged)
	require.NoError(t, err)
	assert.Equal(t, itKafkaConfig(), second)
	assert.Equal(t, itKafkaConfig(), LoadedConfig.ITKafka)
}

// Viper only reads an environment variable for a key it already knows about, so a key with no
// SetDefault is silently ignored by Unmarshal. This proves the it_kafka.* defaults registered in
// addEventConfigDefaults are enough, and that the mapstructure tag on ITKafka is correct.
func TestITKafkaConfigFromEnv(t *testing.T) {
	load := func(t *testing.T) Configuration {
		t.Helper()
		// Match Load's Viper setup without changing the global configuration.
		v := viper.New()
		v.SetConfigType("yaml")
		require.NoError(t, v.ReadConfig(strings.NewReader("")))
		v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
		v.AutomaticEnv()
		setDefaults(v)

		var loaded Configuration
		require.NoError(t, v.Unmarshal(&loaded))
		return loaded
	}

	t.Run("environment overrides", func(t *testing.T) {
		t.Setenv("IT_KAFKA_BOOTSTRAP_SERVERS", "it-broker:9096")
		t.Setenv("IT_KAFKA_SASL_USERNAME", "content-sources")
		t.Setenv("IT_KAFKA_SASL_PASSWORD", "hunter2")
		t.Setenv("IT_KAFKA_CAPATH", "/etc/ssl/it.crt")
		t.Setenv("COPR_INGEST_KAFKA_CLUSTER", KafkaClusterITManaged)

		loaded := load(t)

		assert.Equal(t, "it-broker:9096", loaded.ITKafka.Bootstrap.Servers)
		assert.Equal(t, "content-sources", loaded.ITKafka.Sasl.Username)
		assert.Equal(t, "hunter2", loaded.ITKafka.Sasl.Password)
		assert.Equal(t, "/etc/ssl/it.crt", loaded.ITKafka.Capath)
		assert.Equal(t, KafkaClusterITManaged, loaded.CoprIngest.KafkaCluster)

		// Not set in the environment, so these come from the defaults.
		assert.Equal(t, "SCRAM-SHA-512", loaded.ITKafka.Sasl.Mechanism)
		assert.Equal(t, "SASL_SSL", loaded.ITKafka.Sasl.Protocol)

		// The selector accepts it now that all three required values are present.
		// Set global config temporarily to test the selector
		oldConfig := LoadedConfig
		defer func() { LoadedConfig = oldConfig }()
		LoadedConfig = loaded

		_, err := SelectKafkaConfig(loaded.CoprIngest.KafkaCluster)
		assert.NoError(t, err)
	})

	t.Run("defaults keep the change inert", func(t *testing.T) {
		loaded := load(t)

		assert.Equal(t, KafkaClusterClowder, loaded.CoprIngest.KafkaCluster)
		assert.Empty(t, loaded.ITKafka.Bootstrap.Servers)
		assert.Empty(t, loaded.ITKafka.Sasl.Username)
		assert.Empty(t, loaded.ITKafka.Sasl.Password)
		assert.Empty(t, loaded.ITKafka.Capath)
		assert.Equal(t, "SCRAM-SHA-512", loaded.ITKafka.Sasl.Mechanism)
		assert.Equal(t, "SASL_SSL", loaded.ITKafka.Sasl.Protocol)
	})
}
