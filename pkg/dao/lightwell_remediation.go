package dao

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/lightwell/db/store"
	"github.com/content-services/content-sources-backend/pkg/rbac"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

type ListLightwellRemediationsOptions struct {
	RepositoryUUID   *string
	Ecosystem        string
	PackageName      *string
	UpstreamVersion  *string
	ReleaseVersion   *string
	CveID            *string
	Demo             bool
	EntitledFeatures []string
	Limit            int32
	Offset           int32
}

func (d lightwellPackageDaoImpl) ListRemediations(ctx context.Context, opts ListLightwellRemediationsOptions) ([]api.LightwellRemediationResponse, int64, error) {
	if d.querier == nil {
		return nil, 0, fmt.Errorf("lightwell querier is not initialized")
	}
	if opts.Ecosystem == "" {
		opts.Ecosystem = config.ContentTypePython
	}
	params := store.ListLightwellRemediationsParams{
		Ecosystem:        opts.Ecosystem,
		PackageName:      opts.PackageName,
		UpstreamVersion:  opts.UpstreamVersion,
		ReleaseVersion:   opts.ReleaseVersion,
		CveID:            opts.CveID,
		DemoOrg:          config.LightwellDemoOrg,
		IsDemo:           opts.Demo,
		EntitledFeatures: opts.EntitledFeatures,
		IgnoredNames:     append([]string{}, config.Get().Options.LightwellIgnoreRepos...),
		// nil unless the caller is restricted by Lightwell permissions
		AllowedSecurityLevels: rbac.LightwellSecurityLevelFilter(ctx),
		PageLimit:             opts.Limit,
		PageOffset:            opts.Offset,
	}
	if opts.RepositoryUUID != nil {
		id, err := uuid.Parse(*opts.RepositoryUUID)
		if err != nil {
			return nil, 0, fmt.Errorf("invalid repository uuid: %w", err)
		}
		params.RepositoryUuid = pgtype.UUID{Bytes: id, Valid: true}
	}
	rows, err := d.querier.ListLightwellRemediations(ctx, params)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to list lightwell remediations: %w", err)
	}
	data := make([]api.LightwellRemediationResponse, 0, len(rows))
	var total int64
	for _, row := range rows {
		total = row.TotalCount
		if row.RepositoryUuid == "" {
			continue
		}
		advisories := []api.LightwellRemediationAdvisory{}
		if err := json.Unmarshal(row.Advisories, &advisories); err != nil {
			return nil, 0, fmt.Errorf("failed to decode remediation advisories: %w", err)
		}
		data = append(data, api.LightwellRemediationResponse{
			RepositoryUUID:  row.RepositoryUuid,
			Ecosystem:       row.Ecosystem,
			PackageName:     row.PackageName,
			UpstreamVersion: row.UpstreamVersion,
			ReleaseVersion:  row.ReleaseVersion,
			Advisories:      advisories,
		})
	}
	return data, total, nil
}
