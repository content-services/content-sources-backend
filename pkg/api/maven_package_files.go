package api

// MavenPackageFileResponse describes an actual file in the exact Maven release.
// Internal Pulp identities and content paths are never part of the response.
type MavenPackageFileResponse struct {
	Filename    string  `json:"filename" binding:"required"`
	Category    string  `json:"category" binding:"required" enums:"package,unknown"`
	Packagetype *string `json:"packagetype" binding:"required" extensions:"x-nullable"`      // Known package extension inferred from the discovered filename, or null
	Size        *int64  `json:"size" binding:"required" minimum:"0" extensions:"x-nullable"` // Bytes, or null when unknown
	Sha256      *string `json:"sha256" binding:"required" extensions:"x-nullable"`           // SHA-256, or null when unknown
}

type MavenPackageFileCollectionResponse struct {
	Data  []MavenPackageFileResponse `json:"data"`
	Meta  ResponseMetadata           `json:"meta"`
	Links Links                      `json:"links"`
}

func (r *MavenPackageFileCollectionResponse) SetMetadata(meta ResponseMetadata, links Links) {
	r.Meta = meta
	r.Links = links
}
