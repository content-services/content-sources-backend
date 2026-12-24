package jobs

import (
	"context"

	"github.com/content-services/content-sources-backend/pkg/jfrog_bridge/backfill"
	"github.com/rs/zerolog/log"
)

// BridgeBackfill delivers one partner repository through the shared backfill runner.
// The cloud job passes partner, repository, API URL, limit, and apply. It does
// not pass --dir or --corrections and it does not mount a file drop. Run those
// flags on the local command. cmd/jobs connects to the database before this runs.
func BridgeBackfill(args []string) {
	in, err := backfill.ParseInput(args)
	if err != nil {
		log.Fatal().Err(err).Msg("bridge-backfill inputs")
	}
	if err := backfill.Run(context.Background(), in); err != nil {
		log.Fatal().Err(err).Msg("bridge-backfill")
	}
}
