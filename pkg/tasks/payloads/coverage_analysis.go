package payloads

const (
	CoverageAnalysisModeUploadedFile   = "uploaded-file"
	CoverageAnalysisModeStoredPackages = "stored-packages"
)

type CoverageAnalysisPayload struct {
	Mode               string
	CoverageReportUUID string
	CoverageUploadUUID string
	SessionUUID        string
	Filename           string
	CatalogSource      string
}
