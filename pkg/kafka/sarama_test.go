package kafka

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/IBM/sarama"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func saslConfig(protocol, mechanism string) KafkaConfig {
	var c KafkaConfig
	c.Sasl.Protocol = protocol
	c.Sasl.Mechanism = mechanism
	c.Sasl.Username = "test-user"
	c.Sasl.Password = "test-pass"
	return c
}

func TestNewSaramaConfig(t *testing.T) {
	tests := []struct {
		name          string
		config        KafkaConfig
		wantTLS       bool
		wantSASL      bool
		wantMechanism sarama.SASLMechanism
		wantSCRAMGen  bool
	}{
		{
			name:   "empty config enables nothing",
			config: KafkaConfig{},
		},
		{
			name:          "SASL_SSL with SCRAM-SHA-512 enables both",
			config:        saslConfig("SASL_SSL", "SCRAM-SHA-512"),
			wantTLS:       true,
			wantSASL:      true,
			wantMechanism: sarama.SASLTypeSCRAMSHA512,
			wantSCRAMGen:  true,
		},
		{
			name:          "SASL_PLAINTEXT authenticates without TLS",
			config:        saslConfig("SASL_PLAINTEXT", "SCRAM-SHA-512"),
			wantTLS:       false,
			wantSASL:      true,
			wantMechanism: sarama.SASLTypeSCRAMSHA512,
			wantSCRAMGen:  true,
		},
		{
			name:    "SSL encrypts without authenticating",
			config:  saslConfig("SSL", ""),
			wantTLS: true,
		},
		{
			// Only SCRAM-SHA-512 gets a client generator; PLAIN needs none.
			name:          "SASL_SSL with PLAIN has no SCRAM generator",
			config:        saslConfig("SASL_SSL", "PLAIN"),
			wantTLS:       true,
			wantSASL:      true,
			wantMechanism: sarama.SASLTypePlaintext,
			wantSCRAMGen:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NewSaramaConfig(tt.config)
			require.NoError(t, err)

			assert.Equal(t, tt.wantTLS, got.Net.TLS.Enable)
			assert.Equal(t, tt.wantSASL, got.Net.SASL.Enable)
			if !tt.wantSASL {
				return
			}
			assert.Equal(t, tt.config.Sasl.Username, got.Net.SASL.User)
			assert.Equal(t, tt.config.Sasl.Password, got.Net.SASL.Password)
			assert.Equal(t, tt.wantMechanism, got.Net.SASL.Mechanism)

			if !tt.wantSCRAMGen {
				assert.Nil(t, got.Net.SASL.SCRAMClientGeneratorFunc)
				return
			}
			assert.True(t, got.Net.SASL.Handshake)
			require.NotNil(t, got.Net.SASL.SCRAMClientGeneratorFunc)

			client, ok := got.Net.SASL.SCRAMClientGeneratorFunc().(*SCRAMClient)
			require.True(t, ok)
			assert.Equal(t, 64, client.HashGeneratorFcn().Size())
		})
	}
}

func TestNewSaramaConfigCapath(t *testing.T) {
	t.Run("valid CA is loaded into the TLS config", func(t *testing.T) {
		caPath := writeTestCA(t)

		c := saslConfig("SASL_SSL", "SCRAM-SHA-512")
		c.Capath = caPath

		got, err := NewSaramaConfig(c)
		require.NoError(t, err)
		require.NotNil(t, got.Net.TLS.Config)
		assert.NotNil(t, got.Net.TLS.Config.RootCAs)
		assert.Equal(t, uint16(tls.VersionTLS12), got.Net.TLS.Config.MinVersion)
	})

	t.Run("missing CA file is an error", func(t *testing.T) {
		c := saslConfig("SASL_SSL", "SCRAM-SHA-512")
		c.Capath = filepath.Join(t.TempDir(), "does-not-exist.crt")

		_, err := NewSaramaConfig(c)
		assert.ErrorContains(t, err, "unable to load TLS config")
	})

	t.Run("empty capath leaves TLS on with the system trust store", func(t *testing.T) {
		got, err := NewSaramaConfig(saslConfig("SASL_SSL", "SCRAM-SHA-512"))
		require.NoError(t, err)
		assert.True(t, got.Net.TLS.Enable)
		assert.Nil(t, got.Net.TLS.Config)
	})
}

func TestNewSaramaConsumerConfig(t *testing.T) {
	t.Run("offset reset", func(t *testing.T) {
		tests := []struct {
			reset       string
			want        int64
			wantErrPart string
		}{
			{reset: "", want: sarama.OffsetNewest},
			{reset: "latest", want: sarama.OffsetNewest},
			{reset: "earliest", want: sarama.OffsetOldest},
			// Plausible-looking but wrong: the valid word is "latest".
			{reset: "newest", wantErrPart: "invalid kafka.auto.offset.reset"},
		}
		for _, tt := range tests {
			t.Run("reset="+tt.reset, func(t *testing.T) {
				var c KafkaConfig
				c.Auto.Offset.Reset = tt.reset

				got, err := NewSaramaConsumerConfig(c)
				if tt.wantErrPart != "" {
					assert.ErrorContains(t, err, tt.wantErrPart)
					return
				}
				require.NoError(t, err)
				assert.Equal(t, tt.want, got.Consumer.Offsets.Initial)
			})
		}
	})

	t.Run("retry backoff is applied in milliseconds", func(t *testing.T) {
		var c KafkaConfig
		c.Consumer.Retry.Backoff.Ms = 2000

		got, err := NewSaramaConsumerConfig(c)
		require.NoError(t, err)
		assert.Equal(t, 2*time.Second, got.Consumer.Group.Rebalance.Retry.Backoff)
	})

	t.Run("zero retry backoff leaves the sarama default alone", func(t *testing.T) {
		got, err := NewSaramaConsumerConfig(KafkaConfig{})
		require.NoError(t, err)
		assert.Equal(t, sarama.NewConfig().Consumer.Group.Rebalance.Retry.Backoff,
			got.Consumer.Group.Rebalance.Retry.Backoff)
	})
}

func writeTestCA(t *testing.T) string {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)

	template := x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "TestCA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	require.NoError(t, err)

	path := filepath.Join(t.TempDir(), "ca.crt")
	require.NoError(t, os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600))
	return path
}
