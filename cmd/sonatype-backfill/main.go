package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/jfrog_bridge"
	"github.com/rs/zerolog/log"
)

func main() {
	dir := flag.String("dir", "", "directory that contains backfill-actions.json")
	corrections := flag.String("corrections", "", "corrections directory with vex-sbom-actions.json")
	out := flag.String("out", "", "write the Sonatype object keys under this directory and do not open S3")
	apply := flag.Bool("apply", false, "upload to the Sonatype bucket")
	limit := flag.Int("limit", 0, "maximum versions to process; 0 means all")
	flag.Parse()
	if *dir == "" {
		fmt.Fprintln(os.Stderr, "sonatype-backfill: --dir is required")
		os.Exit(2)
	}

	config.Load()
	config.ConfigureLogging()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := jfrog_bridge.RunSonatypeBackfill(ctx, *dir, *corrections, *out, *apply, *limit); err != nil {
		log.Error().Err(err).Msg("sonatype backfill")
		os.Exit(1)
	}
}
