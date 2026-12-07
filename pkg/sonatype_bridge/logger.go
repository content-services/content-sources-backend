package sonatype_bridge

import (
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

// logger returns a logger tagged with the bridge's consumer group so every
// sonatype-bridge log line can be attributed to its source.
func logger() *zerolog.Logger {
	l := log.With().Str("group", config.Get().SonatypeBridge.ConsumerGroupID).Logger()
	return &l
}
