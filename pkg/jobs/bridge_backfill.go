package jobs

import (
	"context"

	"github.com/content-services/content-sources-backend/pkg/jfrog_bridge/backfill"
	"github.com/rs/zerolog/log"
)

// BridgeBackfill delivers one partner repository through the shared backfill runner.
func BridgeBackfill(args []string) {
	in, err := backfill.ParseInput(args)
	if err != nil {
		log.Fatal().Err(err).Msg("bridge-backfill inputs")
	}
	if err := backfill.Run(context.Background(), in); err != nil {
		log.Fatal().Err(err).Msg("bridge-backfill")
	}
}
