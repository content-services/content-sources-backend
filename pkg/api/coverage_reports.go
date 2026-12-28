package api

import "time"

// CoverageReportResponse represents the coverage report
type CoverageReportResponse struct {
	Session                      *CoverageReportSessionSummary  `json:"session,omitempty"` // Current session on report detail, when visible to the caller.
	CreatedBy                    *string                        `json:"created_by,omitempty"`
	Filename                     *string                        `json:"filename,omitempty"`
	SkippedEntries               *int                           `json:"skipped_entries,omitempty"` // Package entries skipped because no usable identity could be extracted; absent for older reports
	UUID                         string                         `json:"uuid"`
	Status                       string                         `json:"status"`                         // Coverage analysis task status
	InputFormat                  string                         `json:"input_format"`                   // Detected manifest format
	CreatedAt                    time.Time                      `json:"created_at"`                     // Timestamp when the report was created
	CompletedAt                  *time.Time                     `json:"completed_at"`                   // Timestamp when coverage analysis finished
	Total                        int                            `json:"total"`                          // Total packages parsed from the manifest
	ExactMatches                 int                            `json:"exact_matches"`                  // Number of packages with name and version found
	PartialMatches               int                            `json:"partial_matches"`                // Number of packages with name found but not version
	Unmatched                    int                            `json:"unmatched"`                      // Number of packages with name not found
	CoveredCount                 int                            `json:"covered_count"`                  // Packages in the exact, patch, minor, or major Lens buckets
	EcosystemCoverageSummary     []EcosystemCoverageSummary     `json:"ecosystem_coverage_summary"`     // Per-ecosystem breakdown
	EcosystemCoverageCounts      []EcosystemCoverageCounts      `json:"ecosystem_coverage_counts"`      // Per-ecosystem package counts, in the same order as ecosystem_coverage_summary
	EcosystemCoveragePercentages []EcosystemCoveragePercentages `json:"ecosystem_coverage_percentages"` // Per-ecosystem percentages, in the same order as ecosystem_coverage_summary
	CveSummary                   CveCount                       `json:"cve_summary"`                    // Count of CVEs fixed in remediated repos across covered packages, by severity
	AnalysisTaskError            string                         `json:"analysis_task_error,omitempty"`  // Error if coverage analysis task failed
	AnalysisTaskUUID             string                         `json:"analysis_task_uuid"`             // UUID of the coverage analysis task
}

// CveCount represents a count of CVEs bucketed by severity
type CveCount struct {
	Critical  int `json:"critical"`
	Important int `json:"important"`
	Moderate  int `json:"moderate"`
	Low       int `json:"low"`
}

// CveRange represents the min and max CVSS severity scores across a package's CVEs
type CveRange struct {
	Low  float32 `json:"low"`  // Lowest CVSS severity score among the package's CVEs
	High float32 `json:"high"` // Highest CVSS severity score among the package's CVEs
}

// EcosystemCoverageSummary represents the ecosystem breakdown in a coverage report
type EcosystemCoverageSummary struct {
	Ecosystem      string `json:"ecosystem"`
	Supported      bool   `json:"supported"` // Whether the ecosystem is present in the Lightwell catalog.
	Total          int    `json:"total"`
	ExactMatches   int    `json:"exact_matches"`
	PartialMatches int    `json:"partial_matches"`
	Unmatched      int    `json:"unmatched"`
}

// EcosystemCoverageCounts is the number of packages in one ecosystem in each coverage bucket.
type EcosystemCoverageCounts struct {
	Ecosystem   string `json:"ecosystem"`
	Exact       int    `json:"exact"`        // Exact version match
	Major       int    `json:"major"`        // Partial match through the major component
	Minor       int    `json:"minor"`        // Partial match through the minor component
	Patch       int    `json:"patch"`        // Partial match through the patch component
	MajorHigher int    `json:"major_higher"` // User major is higher than every catalog major
	MajorLower  int    `json:"major_lower"`  // User major is lower than every catalog major
	None        int    `json:"none"`         // Name is in the catalog and no closer segment applies
	NoCoverage  int    `json:"no_coverage"`  // Name is not in the catalog
}

// EcosystemCoveragePercentages is the share of one ecosystem's packages in each coverage bucket.
// Each value is a percentage from 0 to 100 with one decimal. Together they sum to 100 when the ecosystem has packages.
type EcosystemCoveragePercentages struct {
	Ecosystem   string  `json:"ecosystem"`
	Exact       float64 `json:"exact"`        // Exact version match
	Major       float64 `json:"major"`        // Partial match through the major component
	Minor       float64 `json:"minor"`        // Partial match through the minor component
	Patch       float64 `json:"patch"`        // Partial match through the patch component
	MajorHigher float64 `json:"major_higher"` // User major is higher than every catalog major
	MajorLower  float64 `json:"major_lower"`  // User major is lower than every catalog major
	None        float64 `json:"none"`         // Name is in the catalog and no closer segment applies
	NoCoverage  float64 `json:"no_coverage"`  // Name is not in the catalog
}

// CoverageReportPackageResponse represents a package in a coverage report
type CoverageReportPackageResponse struct {
	Name                 string   `json:"name"`                   // Package name from the manifest
	Version              string   `json:"version"`                // Package version from the manifest
	Ecosystem            string   `json:"ecosystem"`              // Ecosystem of the package
	Covered              bool     `json:"covered"`                // Whether the package is covered (true = exact or partial match)
	MatchStatus          string   `json:"match_status"`           // Match status of the package (exact, partial, none)
	LightwellVersions    []string `json:"lightwell_versions"`     // Distinct upstream versions of this package in the Lightwell catalog
	NearestHigherVersion string   `json:"nearest_higher_version"` // Smallest catalog upstream version strictly above the manifest version
	MatchSegment         string   `json:"match_segment"`          // How far the catalog version agrees with the manifest version: major, minor, patch, major-higher, major-lower, or none

	CveCount CveCount  `json:"cve_count"`           // Count of CVEs fixed in remediated repos for this package, by severity
	CveRange *CveRange `json:"cve_range,omitempty"` // Min/max CVSS severity score across this package's CVEs; omitted when the package has no CVEs
}

// CoverageReportPackageCollectionResponse represents the paginated response for packages in a coverage report
type CoverageReportPackageCollectionResponse struct {
	Data  []CoverageReportPackageResponse `json:"data"`  // List of packages
	Meta  ResponseMetadata                `json:"meta"`  // Pagination metadata
	Links Links                           `json:"links"` // Navigation links
}

func (r *CoverageReportPackageCollectionResponse) SetMetadata(meta ResponseMetadata, links Links) {
	r.Meta = meta
	r.Links = links
}

// ListCoverageReportPackagesRequest represents the request for listing packages in a coverage report
type ListCoverageReportPackagesRequest struct {
	Ecosystem     string `query:"ecosystem"`      // Optional filter for ecosystem
	Search        string `query:"search"`         // Optional filter for package name
	MatchStatus   string `query:"match_status"`   // Optional filter for match status (exact, partial, none)
	MatchView     string `query:"match_view"`     // Optional filter for Lens buckets (exact, patch, minor, major, none). none is a different major version, or no catalog version
	CveSeverities string `query:"cve_severities"` // Optional filter for CVE severity (critical, important, moderate, low)
	NewlyCovered  bool   `query:"newly_covered"`  // Optional filter for packages unmatched at upload that are now covered in this report
}

// CreateCoverageReportRequest represents the request for creating a coverage report
type CreateCoverageReportRequest struct {
	File              string `form:"file" validate:"required"` // Manifest file
	TrackingRequested bool   `form:"tracking_requested"`       // Request tracking after a successful analysis.
}

// CoverageReportCollectionResponse represents a paginated collection of coverage reports
type CoverageReportCollectionResponse struct {
	Data  []CoverageReportResponse `json:"data"`
	Meta  ResponseMetadata         `json:"meta"`
	Links Links                    `json:"links"`
}

func (r *CoverageReportCollectionResponse) SetMetadata(meta ResponseMetadata, links Links) {
	r.Meta = meta
	r.Links = links
}

// CoverageTrackingStatus represents the session's tracking lifecycle
type CoverageTrackingStatus string

const (
	TrackingDisabled CoverageTrackingStatus = "disabled"
	TrackingPending  CoverageTrackingStatus = "pending"
	TrackingActive   CoverageTrackingStatus = "active"
)

// ListCoverageReportSessionsRequest represents the request for listing coverage report sessions
type ListCoverageReportSessionsRequest struct {
	Search         string                 `query:"search"`          // Optional filter for session display name
	TrackingStatus CoverageTrackingStatus `query:"tracking_status"` // Optional filter for tracking status
}

// CoverageReportSessionResponse represents the session’s tracking state and its latest completed coverage report when available.
type CoverageReportSessionResponse struct {
	UUID                string                  `json:"uuid"`
	DisplayName         string                  `json:"display_name"`
	CreatedAt           time.Time               `json:"created_at"`
	UpdatedAt           time.Time               `json:"updated_at"`
	CreatedBy           *string                 `json:"created_by,omitempty"`
	TrackingStatus      CoverageTrackingStatus  `json:"tracking_status"`
	LastAnalyzedAt      *time.Time              `json:"last_analyzed_at"`
	LastReportUUID      *string                 `json:"last_report_uuid"`
	LastReport          *CoverageReportResponse `json:"last_report,omitempty"`
	InitialReportUUID   *string                 `json:"initial_report_uuid"`
	InitialCoveredCount *int                    `json:"initial_covered_count"`
}

// CoverageReportSessionCollectionResponse is a paginated list of sessions.
type CoverageReportSessionCollectionResponse struct {
	Data  []CoverageReportSessionResponse `json:"data"`
	Meta  ResponseMetadata                `json:"meta"`
	Links Links                           `json:"links"`
}

func (r *CoverageReportSessionCollectionResponse) SetMetadata(meta ResponseMetadata, links Links) {
	r.Meta = meta
	r.Links = links
}

// UpdateCoverageReportSessionRequest contains fields to update on a session.
type UpdateCoverageReportSessionRequest struct {
	DisplayName     *string `json:"display_name,omitempty"`
	TrackingEnabled *bool   `json:"tracking_enabled,omitempty" enums:"false"`
}

// CoverageReportSessionSummary identifies the session associated with a report.
type CoverageReportSessionSummary struct {
	UUID                string                 `json:"uuid"`
	DisplayName         string                 `json:"display_name"`
	CreatedAt           time.Time              `json:"created_at"`
	TrackingStatus      CoverageTrackingStatus `json:"tracking_status"`
	InitialReportUUID   *string                `json:"initial_report_uuid"`
	InitialCoveredCount *int                   `json:"initial_covered_count"`
}
