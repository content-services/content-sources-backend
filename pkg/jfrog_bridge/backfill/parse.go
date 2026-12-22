package backfill

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"strconv"
)

// Input is the shared runner input. The cloud job and the local command set the same fields.
type Input struct {
	Partner     string
	Repository  string
	APIURL      string
	Dir         string
	Corrections string
	Out         string
	Limit       int
	Apply       bool
	// tokens is set by tests. The command leaves it nil and reads clients.lightwell_api.
	tokens *tokenSource
}

func (in Input) upload() bool {
	return in.Apply || in.Out != ""
}

// ParseInput reads the local flags. Empty flags fall back to the cloud environment variables.
func ParseInput(args []string) (Input, error) {
	fs := flag.NewFlagSet("bridge-backfill", flag.ContinueOnError)
	var buf bytes.Buffer
	fs.SetOutput(&buf)

	apiDefault := os.Getenv("BRIDGE_BACKFILL_API_URL")
	if apiDefault == "" {
		apiDefault = defaultAPIURL
	}
	limitDefault := 0
	if raw := os.Getenv("BRIDGE_BACKFILL_LIMIT"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			return Input{}, fmt.Errorf("BRIDGE_BACKFILL_LIMIT: %w", err)
		}
		limitDefault = n
	}
	applyDefault := os.Getenv("BRIDGE_BACKFILL_APPLY") == "true"

	partner := fs.String("partner", os.Getenv("BRIDGE_BACKFILL_PARTNER"), "partner name")
	repository := fs.String("repository", os.Getenv("BRIDGE_BACKFILL_REPOSITORY"), "catalog repository")
	apiURL := fs.String("api-url", apiDefault, "Lightwell API base URL")
	// dir and corrections are local-command flags. The cloud job does not
	// set them and does not mount a drop. cmd/jobs connects to the database
	// before this command runs. Run file drops with the local command.
	dir := fs.String("dir", "", "local directory of backfill-actions.json")
	corrections := fs.String("corrections", "", "local directory of vex-sbom-actions.json")
	limit := fs.Int("limit", limitDefault, "maximum Deliver calls; 0 means the whole list")
	apply := fs.Bool("apply", applyDefault, "upload when true")
	out := fs.String("out", "", "write partner object keys here and do not open the partner client")
	if err := fs.Parse(args); err != nil {
		if buf.Len() > 0 {
			return Input{}, fmt.Errorf("%w: %s", err, stringsTrim(buf.String()))
		}
		return Input{}, err
	}
	if *limit < 0 {
		*limit = 0
	}
	return Input{
		Partner:     *partner,
		Repository:  *repository,
		APIURL:      *apiURL,
		Dir:         *dir,
		Corrections: *corrections,
		Out:         *out,
		Limit:       *limit,
		Apply:       *apply,
	}, nil
}

func stringsTrim(s string) string {
	for len(s) > 0 && (s[len(s)-1] == '\n' || s[len(s)-1] == '\r') {
		s = s[:len(s)-1]
	}
	return s
}
