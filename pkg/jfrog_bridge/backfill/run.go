package backfill

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/jfrog_bridge"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

type services struct {
	deliveryEnabled func(string) error
	applyRegistry   func(partner, artifact, osv, vex string) error
	openHandler     func(string) (jfrog_bridge.PartnerHandler, error)
	openSource      func(catalogRow) (ecosystem, error)
	fetchVersions   func(context.Context, Input, catalogRow, zerolog.Logger) ([]versionRow, error)
	fetchAdvisories func(context.Context, Input, catalogRow, zerolog.Logger) ([]advisoryRow, error)
	loadLocal       func(dir, corrections string) (localIndex, error)
	now             func() time.Time
	credentials     func()
}

func defaultServices(in Input) services {
	return services{
		deliveryEnabled: jfrog_bridge.DeliveryEnabled,
		applyRegistry:   jfrog_bridge.UseCatalogRegistry,
		openHandler: func(name string) (jfrog_bridge.PartnerHandler, error) {
			jfrog_bridge.SetDeliverOut(in.Out)
			return jfrog_bridge.Handler(name)
		},
		openSource:      newEcosystem,
		fetchVersions:   fetchVersions,
		fetchAdvisories: fetchAdvisories,
		loadLocal:       loadLocal,
		now:             time.Now,
		credentials:     logCredentials,
	}
}

// Run selects one partner and one repository, builds the release list, and delivers it.
func Run(ctx context.Context, in Input) error {
	defer jfrog_bridge.SetDeliverOut("")
	return execute(ctx, in, defaultServices(in))
}

func execute(ctx context.Context, in Input, svc services) (err error) {
	if in.APIURL == "" {
		in.APIURL = defaultAPIURL
	}
	if err := refuseOperator("api url", in.APIURL); err != nil {
		return err
	}
	if err := refuseOperator("dir", in.Dir); err != nil {
		return err
	}
	if err := refuseOperator("corrections", in.Corrections); err != nil {
		return err
	}
	if err := refuseOperator("out", in.Out); err != nil {
		return err
	}
	row, err := selectRepository(in.Repository)
	if err != nil {
		return err
	}
	if err := svc.deliveryEnabled(in.Partner); err != nil {
		return err
	}
	rule, ok := channelRules[row.Channel]
	if !ok {
		return fmt.Errorf("%s is not enabled", row.Channel)
	}
	var st *stateStore
	if in.useState() {
		st, err = openState(in)
		if err != nil {
			return err
		}
		defer func() {
			if ferr := st.flush(); ferr != nil {
				log.Error().Err(ferr).Msg("write state file")
				err = errors.Join(err, ferr)
			}
		}()
	}
	svc.credentials()
	if err := svc.applyRegistry(in.Partner, row.artifactBase(), row.osvBase(), row.vexBase()); err != nil {
		return err
	}

	logger := jfrog_bridge.PartnerLog(in.Partner)
	local, err := svc.loadLocal(in.Dir, in.Corrections)
	if err != nil {
		return err
	}
	versions, err := svc.fetchVersions(ctx, in, row, logger)
	if err != nil {
		return err
	}
	advisories, err := svc.fetchAdvisories(ctx, in, row, logger)
	if err != nil {
		return err
	}
	source, err := svc.openSource(row)
	if err != nil {
		return err
	}
	releases := joinReleases(source, versions, advisories)
	for _, purl := range local.purls() {
		found := false
		for _, rel := range releases {
			if rel.Purl == purl {
				found = true
				break
			}
		}
		if !found {
			logger.Error().Str("purl", purl).Msg(purl)
			return fmt.Errorf("local purl is not on the release list")
		}
	}
	var deliverer jfrog_bridge.Deliverer
	if in.upload() {
		handler, err := svc.openHandler(in.Partner)
		if err != nil {
			return err
		}
		var ok bool
		deliverer, ok = handler.(jfrog_bridge.Deliverer)
		if !ok {
			return fmt.Errorf("partner delivery is not enabled")
		}
	} else {
		logCounts(logger, releases)
	}
	calls := 0
	var classes []string
	successSeen := false
	for _, rel := range releases {
		if in.Limit > 0 && calls >= in.Limit {
			break
		}
		if !in.ReprocessAll && st.delivered(rel.Purl) {
			logRelease(logger, in, rel, "already-delivered", "", nil, time.Time{})
			continue
		}
		docs, status, errText, fatal := prepare(ctx, source, rel, rule, local.winning(rel.Purl))
		if fatal != nil {
			logRelease(logger, in, rel, "failed", fatal.Error(), nil, time.Time{})
			_ = st.record(rel.Purl, stateRecord{Status: "failed", Error: fatal.Error(), LastAttempt: svc.now().UTC()}, false)
			return fatal
		}
		if status != "" {
			logRelease(logger, in, rel, status, errText, nil, time.Time{})
			_ = st.record(rel.Purl, stateRecord{Status: status, Error: errText, LastAttempt: svc.now().UTC()}, false)
			continue
		}
		drel := jfrog_bridge.DeliveryRelease{
			Purl:        rel.Purl,
			GroupID:     rel.GroupID,
			ArtifactID:  rel.ArtifactID,
			Version:     rel.Version,
			BaseVersion: rel.BaseVersion,
			Ecosystem:   rel.Ecosystem,
			CVEsFixed:   rel.CVEsFixed,
			Checksums:   rel.Checksums,
		}
		keys, callErr := assembleOrDeliver(ctx, in, deliverer, drel, docs)
		calls++
		if callErr != nil {
			logRelease(logger, in, rel, "failed", callErr.Error(), nil, time.Time{})
			_ = st.record(rel.Purl, stateRecord{Status: "failed", Error: callErr.Error(), LastAttempt: svc.now().UTC()}, false)
			if !successSeen {
				classes = append(classes, failureClass(callErr))
				if class, stop := stopClass(classes); stop {
					return fmt.Errorf("stopped after 20 %s failures", class)
				}
			}
			continue
		}
		successSeen = true
		status = "dry-run"
		at := time.Time{}
		if in.upload() {
			status = "delivered"
			at = svc.now().UTC()
			if in.Out != "" {
				status = "written"
				at = time.Time{}
			}
		}
		logRelease(logger, in, rel, status, "", keys, at)
		if status == statusDelivered {
			delivered := stateRecord{Status: statusDelivered, DeliveredAt: &at, Keys: keys, LastAttempt: at}
			if err := st.record(rel.Purl, delivered, true); err != nil {
				return err
			}
		}
	}
	return nil
}

// assembleOrDeliver builds the partner payload. Apply and Out send it.
// A dry run returns the object keys and does not open a partner client.
func assembleOrDeliver(ctx context.Context, in Input, deliverer jfrog_bridge.Deliverer, rel jfrog_bridge.DeliveryRelease, docs jfrog_bridge.DeliveryDocs) ([]string, error) {
	if !in.upload() {
		files, err := jfrog_bridge.Assemble(in.Partner, ctx, rel, docs)
		if err != nil {
			return nil, err
		}
		keys := make([]string, 0, len(files))
		for _, file := range files {
			keys = append(keys, file.Key)
		}
		return keys, nil
	}
	return deliverer.Deliver(ctx, rel, docs)
}

func prepare(ctx context.Context, source ecosystem, rel Release, rule channelRule, local *localDoc) (jfrog_bridge.DeliveryDocs, string, string, error) {
	if status, why := skipKnown(rel, rule, local); status != "" {
		return jfrog_bridge.DeliveryDocs{}, status, why, nil
	}
	sums, err := source.Checksums(ctx, rel)
	if err != nil {
		return jfrog_bridge.DeliveryDocs{}, "failed", err.Error(), err
	}
	rel.Checksums = sums
	files, err := source.Artifacts(ctx, rel)
	if err != nil {
		return jfrog_bridge.DeliveryDocs{}, "failed", err.Error(), nil
	}
	docs := jfrog_bridge.DeliveryDocs{Files: files}
	if local != nil {
		docs.SBOM = local.sbom
		if rule.RequireVEX {
			docs.VEX = local.vex
			docs.VEXName = local.vexName
		}
	} else {
		sbom, err := source.SBOM(ctx, rel)
		if err != nil {
			return jfrog_bridge.DeliveryDocs{}, "failed", err.Error(), nil
		}
		docs.SBOM = sbom
		if rule.RequireSBOM && len(sbom) == 0 {
			return jfrog_bridge.DeliveryDocs{}, "skipped", "missing SBOM", nil
		}
		if rule.ReadVEX {
			vex, err := source.VEX(ctx, rel, sbom)
			if err != nil {
				return jfrog_bridge.DeliveryDocs{}, "failed", err.Error(), nil
			}
			docs.VEX = vex.Data
			docs.VEXName = vex.Name
			docs.VEXTimestamp = vex.Timestamp
			docs.VEXCVEID = vex.CVEID
			docs.VEXFromPulp = len(vex.Data) > 0
		}
	}
	if rule.RequireSBOM && len(docs.SBOM) == 0 {
		return jfrog_bridge.DeliveryDocs{}, "skipped", "missing SBOM", nil
	}
	if rule.RequireVEX && len(docs.VEX) == 0 {
		return jfrog_bridge.DeliveryDocs{}, "skipped", "missing VEX", nil
	}
	if len(docs.VEX) > 0 {
		bad, err := nonPublicVEXID(docs.VEX)
		if err != nil {
			return jfrog_bridge.DeliveryDocs{}, "failed", err.Error(), nil
		}
		if bad != "" {
			return jfrog_bridge.DeliveryDocs{}, "failed", fmt.Sprintf("vex id %s is not a public CVE", bad), nil
		}
	}
	return docs, "", "", nil
}

func skipKnown(rel Release, rule channelRule, local *localDoc) (string, string) {
	if rule.RequireVEX && len(rel.CVEsFixed) == 0 && (local == nil || !local.hasVEX) {
		return "skipped", "no public CVE"
	}
	if local == nil {
		return "", ""
	}
	if rule.RequireSBOM && !local.hasSBOM {
		return "skipped", "missing SBOM"
	}
	if rule.RequireVEX && !local.hasVEX {
		return "skipped", "missing VEX"
	}
	return "", ""
}

func logCounts(logger zerolog.Logger, releases []Release) {
	packages := map[string]struct{}{}
	cves := map[string]struct{}{}
	empty := 0
	for _, rel := range releases {
		packages[rel.PackageName] = struct{}{}
		if len(rel.CVEsFixed) == 0 {
			empty++
		}
		for _, id := range rel.CVEsFixed {
			cves[id] = struct{}{}
		}
	}
	logger.Info().
		Int("release_count", len(releases)).
		Int("package_count", len(packages)).
		Int("cve_count", len(cves)).
		Int("empty_cves_fixed", empty).
		Msg("backfill counts")
}

func logRelease(logger zerolog.Logger, in Input, rel Release, status, errText string, keys []string, at time.Time) {
	event := logger.Info().
		Str("repository", in.Repository).
		Str("purl", rel.Purl).
		Str("gav", rel.GAV).
		Str("status", status)
	if status == "delivered" && !at.IsZero() {
		event = event.Time("delivered_at", at.UTC())
	}
	if status == "failed" || status == "skipped" {
		event = event.Str("error", errText)
	}
	if len(keys) > 0 {
		event = event.Strs("keys", keys)
	}
	event.Msg("release")
}

func nonPublicVEXID(data []byte) (string, error) {
	var doc struct {
		Vulnerabilities []struct {
			ID string `json:"id"`
		} `json:"vulnerabilities"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return "", fmt.Errorf("parse VEX: %w", err)
	}
	for _, vuln := range doc.Vulnerabilities {
		if vuln.ID == "" {
			continue
		}
		if !jfrog_bridge.IsPublicCVE(vuln.ID) {
			return vuln.ID, nil
		}
	}
	return "", nil
}

func logCredentials() {
	if !config.LoadedConfig.Loaded {
		logState("clients.lightwell_api.client_id", "")
		logState("clients.lightwell_api.client_secret", "")
		return
	}
	cfg := config.Get()
	logState("clients.lightwell_api.client_id", cfg.Clients.LightwellAPI.ClientID)
	logState("clients.lightwell_api.client_secret", cfg.Clients.LightwellAPI.ClientSecret)
	logState("clients.lightwell.username", cfg.Clients.Lightwell.Username)
	logState("clients.lightwell.password", cfg.Clients.Lightwell.Password)
	logState("sonatype_bridge.s3.url", cfg.SonatypeBridge.S3.URL)
	logState("sonatype_bridge.s3.name", cfg.SonatypeBridge.S3.Name)
	logState("sonatype_bridge.s3.region", cfg.SonatypeBridge.S3.Region)
	logState("sonatype_bridge.s3.access_key", cfg.SonatypeBridge.S3.AccessKey)
	logState("sonatype_bridge.s3.secret_key", cfg.SonatypeBridge.S3.SecretKey)
	logState("jfrog_bridge.catalog_token", cfg.JFrogBridge.CatalogToken)
}

func logState(name, value string) {
	state := "unset"
	if value != "" {
		state = "set"
	}
	log.Info().Str("credential", name).Str("state", state).Msg("credential")
}
