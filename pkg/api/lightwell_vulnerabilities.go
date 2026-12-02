package api

import "time"

// LightwellVulnerabilityResponse is a single vulnerability in list responses.
type LightwellVulnerabilityResponse struct {
	UUID               string    `json:"uuid"`                          // UUID of the vulnerability
	VulnerabilityKey   string    `json:"vulnerability_key"`             // Jira issue key (e.g. LTWL-5717)
	VulnerabilityID    string    `json:"vulnerability_id"`              // Business identifier (e.g. LWL-2026-4401)
	Purl               *string   `json:"purl,omitempty"`                // Package URL
	ComponentName      string    `json:"component_name"`                // Component / package name
	Package            string    `json:"package"`                       // Alias of component_name
	ComponentVersion   string    `json:"component_version"`             // Component version
	PublishedVersions  []string  `json:"published_versions"`            // Published package versions that fix this vulnerability
	Title              *string   `json:"title,omitempty"`               // Vulnerability title
	Cwe                *string   `json:"cwe,omitempty"`                 // CWE identifier
	Description        *string   `json:"description,omitempty"`         // Vulnerability description
	Severity           string    `json:"severity"`                      // Severity (Critical, Important, Moderate, Low)
	Cvss               *float64  `json:"cvss,omitempty"`                // CVSS score
	CvssVector         *string   `json:"cvss_vector,omitempty"`         // CVSS vector string
	ExploitTested      bool      `json:"exploit_tested"`                // Whether an exploit was tested
	ReproducerIncluded bool      `json:"reproducer_included"`           // Whether a reproducer is included
	CustomerPriority   *string   `json:"customer_priority,omitempty"`   // Customer priority
	Status             string    `json:"status"`                        // Workflow status. A closure without a shipped fix is Unremediated
	ResolutionReason   *string   `json:"resolution_reason,omitempty"`   // Explanation when a vulnerability is closed without a shipped fix
	OnHoldReasons      []string  `json:"on_hold_reasons,omitempty"`     // Customer-facing reasons an On Hold vulnerability is blocked
	Ecosystem          *string   `json:"ecosystem,omitempty"`           // Derived ecosystem (java, python, javascript, csharp)
	Complexity         string    `json:"complexity"`                    // Standard, Complex, or Extensive
	SubmittedDate      time.Time `json:"submitted_date"`                // Date the vulnerability was submitted
	LastUpdated        time.Time `json:"last_updated"`                  // Last update timestamp
	AgeDays            int       `json:"age_days"`                      // UTC calendar days since submitted_date
	Embargo            bool      `json:"embargo"`                       // Embargo flag
	Duplicate          bool      `json:"duplicate"`                     // True when this finding duplicates another tracker
	DuplicateOf        *string   `json:"duplicate_of,omitempty"`        // Canonical Jira issue key this finding duplicates
	DuplicateOfStatus  *string   `json:"duplicate_of_status,omitempty"` // Beacon status of the canonical tracker, read from that stored issue
	LtwlsuptTicketIDs  []string  `json:"ltwlsupt_ticket_ids"`           // Lightwell support ticket IDs
}

// LightwellVulnerabilityCollectionMeta extends pagination metadata with list aggregates.
type LightwellVulnerabilityCollectionMeta struct {
	ResponseMetadata
	CriticalCount int64            `json:"critical_count"` // Count of Critical severity rows matching filters
	EmbargoCount  int64            `json:"embargo_count"`  // Count of embargoed rows matching filters
	StatusCounts  map[string]int64 `json:"status_counts"`  // Per-status counts matching filters
}

// LightwellVulnerabilityCollectionResponse is a paginated list of vulnerabilities.
type LightwellVulnerabilityCollectionResponse struct {
	Data  []LightwellVulnerabilityResponse     `json:"data"`  // Requested Data
	Meta  LightwellVulnerabilityCollectionMeta `json:"meta"`  // Metadata about the request
	Links Links                                `json:"links"` // Links to other pages of results
}

func (r *LightwellVulnerabilityCollectionResponse) SetMetadata(meta ResponseMetadata, links Links) {
	r.Meta.Limit = meta.Limit
	r.Meta.Offset = meta.Offset
	r.Meta.Count = meta.Count
	r.Links = links
}

// LightwellBeaconStatusResponse is the freshness of the stored beacon data.
type LightwellBeaconStatusResponse struct {
	LastProcessedAt *time.Time `json:"last_processed_at,omitempty"` // When the latest successful beacon sync started
}

// LightwellCustomerIdsResponse is the list of customer IDs that have vulnerabilities.
type LightwellCustomerIdsResponse struct {
	Data []string `json:"data"` // Customer IDs
}

// LightwellLtwlsuptTicketIdsResponse is the distinct Lightwell support ticket IDs for a customer.
type LightwellLtwlsuptTicketIdsResponse struct {
	Data []string `json:"data"` // Lightwell support ticket IDs
}

// LightwellBeaconTotalVulnerabilityMonth is one month of shipped vulnerabilities.
type LightwellBeaconTotalVulnerabilityMonth struct {
	Month       int   `json:"month"`        // Calendar month, 1-12
	GlobalCount int64 `json:"global_count"` // Non-duplicate vulnerabilities shipped to the Lightwell Network
	CIDCount    int64 `json:"cid_count"`    // Those vulnerabilities linked to the requested CID
}

// LightwellBeaconGlobalStatisticsMonth is one month of a CID-scoped count.
type LightwellBeaconGlobalStatisticsMonth struct {
	Month    int   `json:"month"`     // Calendar month, 1-12
	CIDCount int64 `json:"cid_count"` // Count for the requested CID
}

// LightwellBeaconGlobalStatisticsResponse is monthly Beacon activity for one CID.
type LightwellBeaconGlobalStatisticsResponse struct {
	TotalVulnerabilities  []LightwellBeaconTotalVulnerabilityMonth `json:"total_vulnerabilities"`  // Twelve months of shipped vulnerabilities, oldest first, counted in the month the first build shipped, zero when none shipped
	SharedVulnerabilities []LightwellBeaconGlobalStatisticsMonth   `json:"shared_vulnerabilities"` // Twelve months of vulnerabilities also submitted by another CID, zero when none
	SharedPackages        []LightwellBeaconGlobalStatisticsMonth   `json:"shared_packages"`        // Twelve months of packages another CID is also requesting fixes for, zero when none
}
