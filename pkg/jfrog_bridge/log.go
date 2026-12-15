package jfrog_bridge

import (
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

const logComponentKey = "component"
const logComponentValue = "content-bridge"

// bridgeLog returns a logger tagged with component=content-bridge so
// log queries can filter on it. It is derived from log.Logger at call time
// rather than cached, because config.ConfigureLogging replaces log.Logger
// (writers, hooks) after package initialization.
func bridgeLog() *zerolog.Logger {
	logger := log.Logger.With().Str(logComponentKey, logComponentValue).Logger()
	return &logger
}

// partnerLog returns a bridgeLog logger with the partner field set.
func partnerLog(partner string) zerolog.Logger {
	return bridgeLog().With().Str("partner", partner).Logger()
}
