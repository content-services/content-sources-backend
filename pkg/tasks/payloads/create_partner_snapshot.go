package payloads

const CreatePartnerSnapshot = "create-partner-snapshot"

type CreatePartnerSnapshotPayload struct {
	PublicationHref   string
	RepositoryName    string
	RepositoryVersion string // OS version like "9"
	RepositoryArch    string // e.g., "x86_64", "aarch64"

	// Copr metadata, the Copr repository href is read from the publication
	CoprProjectID string
	CoprChroot    string // e.g., "rhel-9-x86_64" or a custom chroot like "custom-1-x86_64"; empty for builds predating this field
	CoprBuildID   string

	// Resumability fields (for distribution creation)
	SnapshotIdent        *string
	SnapshotUUID         *string
	DistributionTaskHref *string
}
