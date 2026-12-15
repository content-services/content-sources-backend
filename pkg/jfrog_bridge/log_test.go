package jfrog_bridge

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// captureGlobalLogger points log.Logger at a buffer for the duration of the
// test. Tests using it must not run in parallel.
func captureGlobalLogger(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	original := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = original })
	return &buf
}

func TestBridgeLog_componentField(t *testing.T) {
	buf := captureGlobalLogger(t)

	bridgeLog().Info().Msg("probe")

	var fields map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &fields))
	assert.Equal(t, logComponentValue, fields[logComponentKey])
	assert.Equal(t, "probe", fields["message"])
}

func TestPartnerLog_inheritsComponent(t *testing.T) {
	buf := captureGlobalLogger(t)

	pl := partnerLog("jfrog")
	pl.Warn().Msg("probe")

	var fields map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &fields))
	assert.Equal(t, logComponentValue, fields[logComponentKey])
	assert.Equal(t, "jfrog", fields["partner"])
}
