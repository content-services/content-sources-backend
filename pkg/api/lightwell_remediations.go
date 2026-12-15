package api

// LightwellRemediationAdvisory is an advisory explicitly associated with a release.
type LightwellRemediationAdvisory struct {
	AdvisoryID string   `json:"advisory_id"`
	Upstream   []string `json:"upstream"`
	Summary    string   `json:"summary"`
}

// LightwellRemediationResponse identifies an exact, currently mirrored release.
type LightwellRemediationResponse struct {
	RepositoryUUID string `json:"repository_uuid" format:"uuid"`
	Ecosystem      string `json:"ecosystem" enums:"python,maven,npm"`
	PackageName    string `json:"package_name"`
	// UpstreamVersion falls back to the stored version for legacy rows without an upstream split.
	UpstreamVersion string                         `json:"upstream_version"`
	ReleaseVersion  string                         `json:"release_version"`
	Advisories      []LightwellRemediationAdvisory `json:"advisories"`
}

type LightwellRemediationCollectionResponse struct {
	Data  []LightwellRemediationResponse `json:"data"`
	Meta  ResponseMetadata               `json:"meta"`
	Links Links                          `json:"links"`
}

func (r *LightwellRemediationCollectionResponse) SetMetadata(meta ResponseMetadata, links Links) {
	r.Meta = meta
	r.Links = links
}
