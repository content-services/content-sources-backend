package main

import (
	"os"

	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/db"
	"github.com/content-services/content-sources-backend/pkg/external_repos/commands"
	"github.com/content-services/content-sources-backend/pkg/tasks/payloads"
	"github.com/rs/zerolog/log"
	"github.com/urfave/cli/v2"
)

func main() {
	config.Load()
	config.ConfigureLogging()
	config.SetupNotifications()
	config.SetupLightwellAdvisoryCreatedEvent()

	err := db.Connect()
	if err != nil {
		log.Panic().Err(err).Msg("Failed to connect to database")
	}

	app := &cli.App{
		Name:  "external-repos",
		Usage: "Manage repositories",
		Commands: []*cli.Command{
			{
				Name:   "cleanup",
				Usage:  commands.CleanupUsage(),
				Action: commands.CleanupAction,
				Flags: []cli.Flag{
					&cli.StringSliceFlag{
						Name:  "type",
						Usage: "Run only the specified cleanup types",
					},
					&cli.StringSliceFlag{
						Name:  "exclude",
						Usage: "Do not run the specified cleanup types",
					},
					&cli.IntFlag{
						Name:        "pulp-orphan-batch-size",
						Usage:       "Batch size to use for pulp-orphan cleanup",
						DefaultText: "5",
					},
					&cli.IntFlag{
						Name:  "snapshot-cleanup-batch-size",
						Usage: "Maximum number of repositories to process during snapshot cleanup",
					},
				},
			},
			{
				Name:  "download",
				Usage: "Download external repo urls",
				Flags: []cli.Flag{
					&cli.StringFlag{
						Name:  "path",
						Usage: "Path to the JSON file to download from",
					},
				},
				Action: commands.DownloadAction,
			},
			{
				Name:   "import",
				Usage:  "Import external repo urls",
				Action: commands.ImportAction,
			},
			{
				Name:   "introspect",
				Usage:  "Introspect a repository",
				Action: commands.IntrospectAction,
				Flags: []cli.Flag{
					&cli.StringSliceFlag{
						Name:     "url",
						Usage:    "URLs of repositories to introspect",
						Required: true,
					},
					&cli.BoolFlag{
						Name:  "force",
						Usage: "Force introspection of the repository",
					},
				},
			},
			{
				Name:   "process-repos",
				Usage:  "Run the process-repos tasks",
				Action: commands.ProcessReposAction,
				Flags: []cli.Flag{
					&cli.IntFlag{
						Name:  "interval",
						Usage: "Number of times a day to run process repos",
					},
				},
			},
			{
				Name:   "sync-lightwell-advisories",
				Usage:  "Sync lightwell OSV advisory data",
				Action: commands.SyncLightwellAdvisoriesAction,
				Flags: []cli.Flag{
					&cli.BoolFlag{
						Name:  "force",
						Usage: "Skip checksum comparison and re-fetch all advisories",
					},
				},
			},
			{
				Name:   "import-lightwell-packages",
				Usage:  "Import lightwell package and version data into the database mirror",
				Action: commands.ImportLightwellPackagesAction,
				Flags: []cli.Flag{
					&cli.BoolFlag{
						Name:  "force",
						Usage: "Re-import matching lightwell repos regardless of repository version",
					},
					&cli.StringFlag{
						Name:  "ecosystem",
						Usage: "Limit to one ecosystem: maven, python, or npm. Default is all three",
					},
					&cli.StringFlag{
						Name:  "repository",
						Usage: "Limit to one repository configuration name",
					},
				},
			},
			{
				Name:   "coverage-analysis",
				Usage:  "Run a coverage analysis",
				Action: commands.CoverageAnalysisAction,
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "mode", Usage: "Analysis mode: " + payloads.CoverageAnalysisModeStoredPackages, Required: true},
					&cli.StringFlag{Name: "session-uuid", Usage: "UUID of the active coverage report session", Required: true},
					&cli.StringFlag{Name: "catalog-source", Usage: "Catalog to compare against (db or pulp)", Value: config.CatalogSourceDB},
				},
			},
			{
				Name:   "snapshot",
				Usage:  "Snapshot a repository",
				Action: commands.SnapshotAction,
				Flags: []cli.Flag{
					&cli.StringSliceFlag{
						Name:     "url",
						Usage:    "URLs of repositories to snapshot",
						Required: true,
					},
					&cli.BoolFlag{
						Name:  "force",
						Usage: "Force snapshot of the repository",
					},
					&cli.BoolFlag{
						Name:  "introspect",
						Usage: "Introspect the repository before snapshotting",
					},
				},
			},
		},
	}

	if err := app.Run(os.Args); err != nil {
		log.Error().Msgf("error: %v", err)
		os.Exit(1)
	}
}
