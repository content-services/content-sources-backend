package jfrog_bridge

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBridgeLogger_componentField(t *testing.T) {
	var buf bytes.Buffer
	saved := logger
	t.Cleanup(func() { logger = saved })

	logger = zerolog.New(&buf).With().Str(logComponentKey, logComponentValue).Logger()
	logger.Info().Msg("probe")

	var fields map[string]string
	require.NoError(t, json.Unmarshal(buf.Bytes(), &fields))
	assert.Equal(t, logComponentValue, fields[logComponentKey])
}

func TestPartnerLogger_inheritsComponent(t *testing.T) {
	var buf bytes.Buffer
	saved := logger
	t.Cleanup(func() { logger = saved })

	logger = zerolog.New(&buf).With().Str(logComponentKey, logComponentValue).Logger()
	pl := partnerLogger("jfrog")
	pl.Warn().Msg("probe")

	var fields map[string]string
	require.NoError(t, json.Unmarshal(buf.Bytes(), &fields))
	assert.Equal(t, logComponentValue, fields[logComponentKey])
	assert.Equal(t, "jfrog", fields["partner"])
}
