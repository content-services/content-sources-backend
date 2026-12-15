package jfrog_bridge

import (
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

const logComponentKey = "component"
const logComponentValue = "content-bridge"

// logger is the package root logger. All jfrog_bridge log lines should use
// logger or a child derived from it so log queries can filter on
// component=content-bridge.
var logger = log.With().Str(logComponentKey, logComponentValue).Logger()

// partnerLogger returns a child logger with the partner field set.
func partnerLogger(partner string) zerolog.Logger {
	return logger.With().Str("partner", partner).Logger()
}
