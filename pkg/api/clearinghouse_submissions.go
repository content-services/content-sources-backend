package api

import "time"

const (
	ClearinghouseSubmissionStatusPending   = "pending"
	ClearinghouseSubmissionStatusSubmitted = "submitted"
	ClearinghouseSubmissionStatusProcessed = "processed"
	// ClearinghouseSubmissionStatusStale is a pending submission that was not submitted within the submit window.
	ClearinghouseSubmissionStatusStale = "stale"
	// ClearinghouseSubmissionStatusDeleted is a submission whose files and parsed packages were deleted after its retention ended. The submission itself is kept.
	ClearinghouseSubmissionStatusDeleted = "deleted"
)

// Clearinghouse submission timeframes, counted from when the submission was created
// unless noted otherwise. The clearinghouse uploads S3 bucket has a lifecycle rule
// that deletes every object after ClearinghouseS3RetentionDays, so the other
// timeframes must end before it.
const (
	// ClearinghouseSubmitWindowDays is how long a customer has to submit a pending
	// submission. After that the submission becomes stale.
	ClearinghouseSubmitWindowDays = 45
	// ClearinghousePurgeGraceDays is how long files are kept after a submission is
	// processed (counted from processed_at) or becomes stale.
	ClearinghousePurgeGraceDays = 7
	// ClearinghouseS3RetentionDays is when the S3 bucket lifecycle rule deletes the
	// files. It must match the rule configured on the bucket.
	ClearinghouseS3RetentionDays = 90

	ClearinghouseSubmitWindow = ClearinghouseSubmitWindowDays * 24 * time.Hour
	ClearinghousePurgeGrace   = ClearinghousePurgeGraceDays * 24 * time.Hour
	ClearinghouseS3Retention  = ClearinghouseS3RetentionDays * 24 * time.Hour

	// ClearinghouseCustomerWarningDays and ClearinghouseCustomerCriticalDays are how
	// many days before a customer's deadline the retention warning becomes warning
	// and critical.
	ClearinghouseCustomerWarningDays  = 15
	ClearinghouseCustomerCriticalDays = 7
	// ClearinghouseReaderWarningDays is how many days before the storage retention
	// expires a clearinghouse read user is warned about a submitted submission.
	ClearinghouseReaderWarningDays = 14
)

// Retention warning levels and reasons.
const (
	ClearinghouseRetentionWarningLevelWarning  = "warning"
	ClearinghouseRetentionWarningLevelCritical = "critical"

	// ClearinghouseRetentionWarningReasonSubmitDeadline counts down to stale_at, after which a pending submission can no longer be submitted.
	ClearinghouseRetentionWarningReasonSubmitDeadline = "submit_deadline"
	// ClearinghouseRetentionWarningReasonFilesDeletion counts down to when the submission files are deleted.
	ClearinghouseRetentionWarningReasonFilesDeletion = "files_deletion"
)

// ClearinghouseEcosystemUnknown is the ecosystem reported for packages whose packageurl does not parse as a Package URL.
const ClearinghouseEcosystemUnknown = "Unknown"

// Reasons a submission package is invalid, reported as invalid_reason.
const (
	// ClearinghouseInvalidReasonNotAPurl means the packageurl does not parse as a Package URL.
	ClearinghouseInvalidReasonNotAPurl = "not_a_purl"
	// ClearinghouseInvalidReasonMissingVersion means the packageurl is a Package URL without a version.
	ClearinghouseInvalidReasonMissingVersion = "missing_version"
)

// ClearinghouseSubmissionFile is a file stored with a clearinghouse submission.
type ClearinghouseSubmissionFile struct {
	UUID     string `json:"uuid"`
	Filename string `json:"filename"`
	Username string `json:"username"`
	// Submission is true for the file holding the intake submission JSON itself (not a reproducer or other attachment).
	Submission bool      `json:"submission"`
	CreatedAt  time.Time `json:"created_at"`
	// ScanStatus says how much of this reproducer file was scanned for possible personal data and secrets: scanned, partially_scanned (a plain tar with members that are not UTF-8 text, which were skipped), or not_scanned. Only UTF-8 text files and plain uncompressed tar archives of up to 10 MiB are scanned. Absent for the submission JSON, whose findings are on the submission, and for files uploaded before scanning was added.
	ScanStatus *string `json:"scan_status,omitempty" enums:"scanned,partially_scanned,not_scanned"`
	// NotScannedReason says why the file was not scanned: too_large, compressed, or binary. Present only when scan_status is not_scanned.
	NotScannedReason *string `json:"not_scanned_reason,omitempty" enums:"too_large,compressed,binary"`
	// FindingsSummary counts the possible personal data and secrets found in the scanned content of this file. The file is stored unchanged. Present when scan_status is scanned or partially_scanned.
	FindingsSummary *ClearinghouseFindingsSummary `json:"findings_summary,omitempty"`
	// CanDelete is true when the caller can delete this file.
	CanDelete bool `json:"can_delete"`
	// CanDownload is true when the caller can download this file.
	CanDownload bool `json:"can_download"`
}

// ClearinghouseSubmission is one customer clearinghouse upload and the files stored with it.
type ClearinghouseSubmission struct {
	UUID               string     `json:"uuid"`
	OrgID              string     `json:"org_id"`
	Username           string     `json:"username"`
	Name               string     `json:"name"`
	CreatedAt          time.Time  `json:"created_at"`
	SubmittedAt        *time.Time `json:"submitted_at,omitempty"`
	SubmittedBy        *string    `json:"submitted_by,omitempty"`
	ProcessedAt        *time.Time `json:"processed_at,omitempty"`
	ProcessedBy        *string    `json:"processed_by,omitempty"`
	VulnerabilityCount *int       `json:"vulnerability_count,omitempty"`
	// Status is pending until the author submits it, then submitted, then processed once a clearinghouse read user processes it. A pending submission that is not submitted by retention.stale_at becomes stale; stale submissions are only visible to the customer's org. Once its retention ends, the submission's files and parsed packages are deleted and its status becomes deleted; submitted_at and processed_at still show how far it got. Deleted submissions that were never submitted are only visible to the customer's org.
	Status       string  `json:"status" enums:"pending,submitted,processed,stale,deleted"`
	ErrorMessage *string `json:"error_message,omitempty"`
	// Retention is when the submission's files are deleted, and the warning to show the caller about it.
	Retention ClearinghouseRetention `json:"retention"`
	// PackageSummary is the per-ecosystem breakdown of the packages in the submission JSON. Absent for submissions created before package parsing was added.
	PackageSummary *ClearinghousePackageSummary `json:"package_summary,omitempty"`
	// FindingsSummary counts the possible personal data and secrets found in the submission JSON. The submission is stored unchanged. Counts can include false positives, and zero does not prove the submission holds no sensitive data. Absent for submissions created before scanning was added.
	FindingsSummary *ClearinghouseFindingsSummary `json:"findings_summary,omitempty"`
	// CanDelete is true when the caller can delete the submission.
	CanDelete bool `json:"can_delete"`
	// CanDownload is true when the caller can download the submission and its files.
	CanDownload bool `json:"can_download"`
	// CanAddReproducers is true when the caller can add files to the submission.
	CanAddReproducers bool `json:"can_add_reproducers"`
	// CanSubmit is true when the caller can submit the submission.
	CanSubmit bool `json:"can_submit"`
	// CanProcess is true when the caller can mark the submission as processed.
	CanProcess bool                          `json:"can_process"`
	Files      []ClearinghouseSubmissionFile `json:"files"`
}

// ClearinghouseRetention is when a submission's files are deleted, and the warning to show the caller about it.
type ClearinghouseRetention struct {
	// StaleAt is when a pending submission becomes stale if it is not submitted. Present only while the submission is pending.
	StaleAt *time.Time `json:"stale_at,omitempty"`
	// FilesDeletionAt is when the submission's files and parsed packages will be deleted if the status does not change, or when they were deleted. Deletion runs periodically, so it can happen a few hours later.
	FilesDeletionAt time.Time `json:"files_deletion_at"`
	// ExpiresAt is when the storage retention deletes the submission's files whatever the status.
	ExpiresAt time.Time `json:"expires_at"`
	// DeletedAt is when the submission's files and parsed packages were deleted. Present only when the status is deleted.
	DeletedAt *time.Time `json:"deleted_at,omitempty"`
	// Warning is the retention warning to show this caller. Absent when there is nothing to warn about.
	Warning *ClearinghouseRetentionWarning `json:"warning,omitempty"`
}

// ClearinghouseRetentionWarning is a retention warning for the caller. Customers in the submission's org are warned about the submit deadline of a pending submission and the files deletion of a stale one. Clearinghouse read users are warned about the files deletion of a submitted submission close to its storage retention.
type ClearinghouseRetentionWarning struct {
	// Level is warning or critical.
	Level string `json:"level" enums:"warning,critical"`
	// Reason is what the warning counts down to: submit_deadline (retention.stale_at) or files_deletion (retention.files_deletion_at or retention.expires_at).
	Reason string `json:"reason" enums:"submit_deadline,files_deletion"`
	// At is the time the warning counts down to.
	At time.Time `json:"at"`
	// DaysRemaining is the number of days until at, rounded up. Zero once at has passed.
	DaysRemaining int `json:"days_remaining"`
}

// ClearinghouseSubmissionWithCID is a clearinghouse submission returned by list and get.
type ClearinghouseSubmissionWithCID struct {
	ClearinghouseSubmission
	// Customer identifier. Only visible to internal users.
	CID string `json:"cid"`
}

// ReportedVulnerability is a single reported vulnerability within an intake submission.
type ReportedVulnerability struct {
	VulnerabilityID    string  `json:"vulnerability_id" validate:"required"`
	Packageurl         string  `json:"packageurl" validate:"required"`
	ComponentName      string  `json:"component_name"`
	ComponentVersion   string  `json:"component_version"`
	Title              string  `json:"title" validate:"required"`
	Description        string  `json:"description" validate:"required"`
	CvssSeverity       string  `json:"cvss_severity"`
	CvssScore          float64 `json:"cvss_score"`
	Cwe                *string `json:"cwe,omitempty"`
	CvssVector         *string `json:"cvss_vector,omitempty"`
	ExploitTested      *bool   `json:"exploit_tested,omitempty"`
	ReproducerFilename *string `json:"reproducer_filename,omitempty"`
	CustomerPriority   *string `json:"customer_priority,omitempty"`
}

// IntakeSubmission is a vulnerability intake submission body posted to create a clearinghouse submission.
type IntakeSubmission struct {
	// Name is a user-facing label for the submission. Required.
	Name            string                  `json:"name"`
	Vulnerabilities []ReportedVulnerability `json:"vulnerabilities"`
}

// ClearinghouseSubmissionCollectionResponse is a paginated list of clearinghouse submissions.
type ClearinghouseSubmissionCollectionResponse struct {
	Data  []ClearinghouseSubmissionWithCID `json:"data"`
	Meta  ResponseMetadata                 `json:"meta"`
	Links Links                            `json:"links"`
}

func (r *ClearinghouseSubmissionCollectionResponse) SetMetadata(meta ResponseMetadata, links Links) {
	r.Meta = meta
	r.Links = links
}

// ClearinghousePackageSummary summarizes the unique packages referenced by a submission's vulnerabilities.
type ClearinghousePackageSummary struct {
	// Total is the number of unique packages. A package is unique by ecosystem, namespace, name and version; invalid packageurls are unique by their value.
	Total int `json:"total"`
	// InvalidPurls is the number of unique packageurls that are invalid: they do not parse as a Package URL (counted under the Unknown ecosystem) or have no version (counted under their ecosystem).
	InvalidPurls int `json:"invalid_purls"`
	// Ecosystems is the per-ecosystem breakdown, largest first.
	Ecosystems []ClearinghousePackageEcosystemSummary `json:"ecosystems"`
}

// ClearinghouseFindingsSummary counts the possible personal data and secrets found in a submission JSON, by kind. Every occurrence is counted.
type ClearinghouseFindingsSummary struct {
	// Total is the number of findings across all kinds.
	Total int `json:"total"`
	// Emails is the number of email addresses found.
	Emails int `json:"emails"`
	// HomeUsernames is the number of usernames found in home directory paths such as /home/<user>.
	HomeUsernames int `json:"home_usernames"`
	// Credentials is the number of tokens, keys, and other credentials found.
	Credentials int `json:"credentials"`
	// IPAddresses is the number of IPv4 and IPv6 addresses found.
	IPAddresses int `json:"ip_addresses"`
}

// ClearinghousePackageEcosystemSummary is the number of unique packages in one ecosystem.
type ClearinghousePackageEcosystemSummary struct {
	Ecosystem string `json:"ecosystem"`
	Total     int    `json:"total"`
}

// ClearinghouseSubmissionPackage is one unique package referenced by a submission's vulnerabilities.
type ClearinghouseSubmissionPackage struct {
	// Packageurl is the packageurl as submitted.
	Packageurl string `json:"packageurl"`
	// Ecosystem is the package ecosystem, or Unknown when the packageurl does not parse as a Package URL.
	Ecosystem string `json:"ecosystem"`
	// Name is the package name including its namespace. Empty when the packageurl does not parse as a Package URL.
	Name string `json:"name"`
	// Version is the package version. Empty when the packageurl does not parse as a Package URL or has no version.
	Version string `json:"version"`
	// ValidPurl is false when the packageurl does not parse as a Package URL or has no version.
	ValidPurl bool `json:"valid_purl"`
	// InvalidReason is a fixed code saying why the package is invalid. Set only when valid_purl is false.
	InvalidReason *string `json:"invalid_reason,omitempty" enums:"not_a_purl,missing_version"`
	// InvalidDetail is a human-readable explanation of invalid_reason, such as the Package URL parser error. Set only when valid_purl is false.
	InvalidDetail *string `json:"invalid_detail,omitempty"`
}

// ClearinghouseSubmissionPackageCollectionResponse is a paginated list of the packages in a submission.
type ClearinghouseSubmissionPackageCollectionResponse struct {
	Data  []ClearinghouseSubmissionPackage `json:"data"`
	Meta  ResponseMetadata                 `json:"meta"`
	Links Links                            `json:"links"`
}

func (r *ClearinghouseSubmissionPackageCollectionResponse) SetMetadata(meta ResponseMetadata, links Links) {
	r.Meta = meta
	r.Links = links
}
