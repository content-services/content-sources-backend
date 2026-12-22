package jfrog_bridge

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/content-services/content-sources-backend/pkg/config"
)

const (
	sonatypePartnerName = "sonatype"
	vexDir              = "vex"
)

// optionalClassifiers are classified JARs added to the bundle when published.
var optionalClassifiers = []string{"sources", "javadoc"}

var sonatypePartner = partner{
	name:             sonatypePartnerName,
	displayName:      "Sonatype",
	enabled:          func() bool { return config.Get().SonatypeBridge.Enabled },
	consumerGroupID:  func() string { return config.Get().SonatypeBridge.ConsumerGroupID },
	adminFeature:     func() config.Feature { return config.Get().Features.AdminSonatypeUpload },
	supportsDelivery: true,
	assemble:         assembleSonatype,
	setRegistry: func(artifact, osv, vex string) {
		cfg := config.Get()
		cfg.SonatypeBridge.RegistryURL = artifact
		cfg.SonatypeBridge.RegistryOSVURL = osv
		cfg.SonatypeBridge.RegistryVEXURL = vex
	},
	newHandler: func() (PartnerHandler, error) {
		if deliverOutDir != "" {
			uploader, err := newDirUploader(deliverOutDir)
			if err != nil {
				return nil, err
			}
			return newSonatypeHandler(nil, uploader), nil
		}
		cfg := loadSonatypeConfig()
		uploader, err := newS3Uploader(cfg)
		if err != nil {
			return nil, err
		}
		return newSonatypeHandler(newRegistryClient(cfg.registryConfig), uploader), nil
	},
}

// sonatypeHandler delivers a flat zip bundle, the SBOM, its signature, and
// the VEX document to the partner-owned S3 bucket.
type sonatypeHandler struct {
	registry RegistryClient
	s3       S3Uploader
}

func newSonatypeHandler(registry RegistryClient, s3 S3Uploader) *sonatypeHandler {
	return &sonatypeHandler{registry: registry, s3: s3}
}

func (h *sonatypeHandler) Name() string { return sonatypePartnerName }

// Process runs the full Sonatype pipeline for a single remediation.
func (h *sonatypeHandler) Process(ctx context.Context, rem Remediation) error {
	partner := h.Name()

	// 1a. Fetch JAR from registry
	logPartnerPipeline(partner, rem, "fetching JAR from registry")
	jarData, jarSHA256, err := h.registry.FetchJAR(ctx, rem.GroupID, rem.ArtifactID, rem.Version)
	if err != nil {
		return fmt.Errorf("fetch JAR: %w", err)
	}

	// 1b. Verify JAR integrity against notification checksum
	jarFilename := fmt.Sprintf("%s-%s.jar", rem.ArtifactID, rem.Version)
	if err := verifyJARChecksum(jarFilename, jarSHA256, rem.Checksums); err != nil {
		return fmt.Errorf("checksum verification: %w", err)
	}

	logPartnerPipeline(partner, rem, "fetching POM from registry")
	pomData, err := h.registry.FetchPOM(ctx, rem.GroupID, rem.ArtifactID, rem.Version)
	if err != nil {
		return fmt.Errorf("fetch POM: %w", err)
	}

	bundleFiles := []bundleFile{
		{Name: jarFilename, Data: jarData},
		{Name: fmt.Sprintf("%s-%s.pom", rem.ArtifactID, rem.Version), Data: pomData},
	}
	for _, classifier := range optionalClassifiers {
		logPartnerPipeline(partner, rem, "fetching classified JAR from registry", pipelineLogStr("classifier", classifier))
		data, err := h.registry.FetchClassifier(ctx, rem.GroupID, rem.ArtifactID, rem.Version, classifier)
		if err != nil {
			return fmt.Errorf("fetch %s JAR: %w", classifier, err)
		}
		if data == nil {
			continue
		}
		bundleFiles = append(bundleFiles, bundleFile{
			Name: fmt.Sprintf("%s-%s-%s.jar", rem.ArtifactID, rem.Version, classifier),
			Data: data,
		})
	}

	// 2. Fetch OSV records
	logPartnerPipeline(partner, rem, "fetching OSV records from registry", pipelineLogStr("base_version", rem.BaseVersion))
	osvRecords, err := h.registry.FetchOSVRecords(ctx, rem.GroupID, rem.ArtifactID, rem.BaseVersion)
	if err != nil {
		return fmt.Errorf("fetch OSV records: %w", err)
	}

	// 2b. Validate OSV records contain only public CVEs
	if err := ValidateOSVRecords(osvRecords); err != nil {
		return fmt.Errorf("content embargo check: %w", err)
	}

	// 3. Fetch the enriched SBOM and its RADAS signature from Pulp Maven.
	logPartnerPipeline(partner, rem, "fetching SBOM from registry")
	sbomData, sbomASC, err := h.registry.FetchSBOM(ctx, rem.GroupID, rem.ArtifactID, rem.Version)
	if err != nil {
		return fmt.Errorf("fetch SBOM: %w", err)
	}

	// 4. Fetch the VEX whose BOM-Link matches this SBOM and name it for delivery.
	serial, err := sbomSerialNumber(sbomData)
	if err != nil {
		return fmt.Errorf("sbom serialNumber: %w", err)
	}
	logPartnerPipeline(partner, rem, "fetching VEX from registry", pipelineLogStr("sbom_serial", serial))
	vexDoc, err := h.registry.FetchVEX(ctx, rem.CVEsFixed, rem.GroupID, rem.ArtifactID, rem.Version, serial, sbomTimestamp(sbomData))
	if err != nil {
		return fmt.Errorf("fetch VEX: %w", err)
	}
	vexName, err := sonatypeVEXName(vexDoc)
	if err != nil {
		return fmt.Errorf("fetch VEX %s: %w", vexDoc.Filename, err)
	}

	// 5. Derive the bucket layout from the SBOM and check it describes this artifact.
	coords, err := parseBOMCoordinates(sbomData, rem)
	if err != nil {
		return fmt.Errorf("SBOM coordinates: %w", err)
	}
	if err := validateCoordinates(coords, rem); err != nil {
		return fmt.Errorf("SBOM coordinates: %w", err)
	}

	// 6. Build the flat zip bundle (JAR, POM, optional sources/javadoc).
	zipData, err := buildBundleZip(bundleFiles)
	if err != nil {
		return fmt.Errorf("build bundle: %w", err)
	}

	// 7. Upload to the partner S3 bucket. The VEX document goes under the
	// bucket-root vex/ directory. The SBOM goes last so its presence marks
	// a complete delivery.
	keyBase := fmt.Sprintf("%s/%s-%s", bundleBasePath(coords), coords.Name, coords.Version)
	zipPath := keyBase + ".zip"
	sbomPath := keyBase + ".bom.json"

	logPartnerPipeline(partner, rem, "uploading bundle to partner S3")
	if err := h.s3.UploadFile(ctx, zipPath, zipData, "application/zip"); err != nil {
		return fmt.Errorf("upload bundle: %w", err)
	}
	logPartnerPipeline(partner, rem, "uploading SBOM signature to partner S3")
	if err := h.s3.UploadFile(ctx, sbomPath+".asc", sbomASC, "application/pgp-signature"); err != nil {
		return fmt.Errorf("upload SBOM signature: %w", err)
	}
	logPartnerPipeline(partner, rem, "uploading VEX to partner S3", pipelineLogStr("vex_name", vexName))
	if err := h.s3.UploadRootFile(ctx, vexDir+"/"+vexName, vexDoc.Data, "application/json"); err != nil {
		return fmt.Errorf("upload VEX %s: %w", vexName, err)
	}
	logPartnerPipeline(partner, rem, "uploading SBOM to partner S3")
	if err := h.s3.UploadFile(ctx, sbomPath, sbomData, "application/json"); err != nil {
		return fmt.Errorf("upload SBOM: %w", err)
	}

	return nil
}

// assembleSonatype builds the flat zip, then the VEX object, then the SBOM.
// It does not upload. No key ends in .asc and no OSV object is written.
func assembleSonatype(_ context.Context, rel DeliveryRelease, docs DeliveryDocs) ([]AssembledFile, error) {
	files := make([]bundleFile, 0, len(docs.Files))
	for _, f := range docs.Files {
		if len(f.Data) == 0 || strings.HasSuffix(f.Name, ".asc") {
			continue
		}
		files = append(files, bundleFile(f))
	}
	if len(files) == 0 {
		return nil, errors.New("no artifact files")
	}
	rem := Remediation{GroupID: rel.GroupID, ArtifactID: rel.ArtifactID, Version: rel.Version}
	coords, err := deliveryCoordinates(docs.SBOM, rel, rem)
	if err != nil {
		return nil, err
	}
	vexName := ""
	if len(docs.VEX) > 0 {
		vexName, err = deliveryVEXName(docs)
		if err != nil {
			return nil, err
		}
	}
	zipData, err := buildBundleZip(files)
	if err != nil {
		return nil, fmt.Errorf("build bundle: %w", err)
	}
	keyBase := fmt.Sprintf("%s/%s-%s", bundleBasePath(coords), coords.Name, coords.Version)
	out := []AssembledFile{{
		Key:         keyBase + ".zip",
		Data:        zipData,
		ContentType: "application/zip",
	}}
	if vexName != "" {
		out = append(out, AssembledFile{
			Key:         vexDir + "/" + vexName,
			Data:        docs.VEX,
			ContentType: "application/json",
		})
	}
	if len(docs.SBOM) > 0 {
		out = append(out, AssembledFile{
			Key:         keyBase + ".bom.json",
			Data:        docs.SBOM,
			ContentType: "application/json",
		})
	}
	return out, nil
}

// Deliver uploads the assembled zip, VEX, and SBOM. The SBOM is last.
// No key ends in .asc and no OSV object is written.
func (h *sonatypeHandler) Deliver(ctx context.Context, rel DeliveryRelease, docs DeliveryDocs) ([]string, error) {
	if h.s3 == nil {
		return nil, errors.New("partner client is not open")
	}
	files, err := Assemble(h.Name(), ctx, rel, docs)
	if err != nil {
		return nil, err
	}
	rem := Remediation{GroupID: rel.GroupID, ArtifactID: rel.ArtifactID, Version: rel.Version}
	zipPath, zipData, vexPath, vexData, sbomPath, sbom := sonatypeUploadParts(files)
	return h.uploadDeliverObjects(ctx, rem, zipPath, zipData, vexPath, vexData, sbomPath, sbom)
}

// sonatypeUploadParts keeps the upload order: zip, then VEX, then SBOM.
func sonatypeUploadParts(files []AssembledFile) (zipPath string, zipData []byte, vexPath string, vexData []byte, sbomPath string, sbom []byte) {
	if len(files) == 0 {
		return "", nil, "", nil, "", nil
	}
	zipPath = files[0].Key
	zipData = files[0].Data
	rest := files[1:]
	if len(rest) > 0 && strings.HasPrefix(rest[0].Key, vexDir+"/") {
		vexPath = rest[0].Key
		vexData = rest[0].Data
		rest = rest[1:]
	}
	if len(rest) > 0 {
		sbomPath = rest[0].Key
		sbom = rest[0].Data
	}
	return zipPath, zipData, vexPath, vexData, sbomPath, sbom
}

// uploadDeliverObjects writes the zip, then the VEX, then the SBOM.
// The SBOM is written only when the zip and any VEX were stored or matched.
// A present object is logged and does not stop the later releases.
func (h *sonatypeHandler) uploadDeliverObjects(ctx context.Context, rem Remediation, zipPath string, zipData []byte, vexPath string, vexData []byte, sbomPath string, sbom []byte) ([]string, error) {
	var keys []string
	var missed []string
	logPartnerPipeline(h.Name(), rem, "uploading bundle to partner S3")
	zipOK, err := h.putDeliverObject(ctx, zipPath, zipData, "application/zip", false)
	if err != nil {
		return nil, fmt.Errorf("upload bundle: %w", err)
	}
	if zipOK {
		keys = append(keys, zipPath)
	} else {
		missed = append(missed, zipPath)
	}
	vexOK := true
	if len(vexData) > 0 {
		vexOK = false
		logPartnerPipeline(h.Name(), rem, "uploading VEX to partner S3", pipelineLogStr("vex_name", path.Base(vexPath)))
		ok, err := h.putDeliverObject(ctx, vexPath, vexData, "application/json", true)
		if err != nil {
			return keys, fmt.Errorf("upload VEX %s: %w", path.Base(vexPath), err)
		}
		if ok {
			keys = append(keys, vexPath)
			vexOK = true
		} else {
			missed = append(missed, vexPath)
		}
	}
	if sbomPath != "" && zipOK && vexOK {
		logPartnerPipeline(h.Name(), rem, "uploading SBOM to partner S3")
		ok, err := h.putDeliverObject(ctx, sbomPath, sbom, "application/json", false)
		if err != nil {
			return keys, fmt.Errorf("upload SBOM: %w", err)
		}
		if ok {
			keys = append(keys, sbomPath)
		} else {
			missed = append(missed, sbomPath)
		}
	} else if sbomPath != "" {
		missed = append(missed, sbomPath)
	}
	if err := refuseSignatureKeys(keys); err != nil {
		return nil, err
	}
	if len(missed) > 0 {
		return keys, fmt.Errorf("not uploaded: %s", strings.Join(missed, ", "))
	}
	return keys, nil
}

// putDeliverObject reports whether the key was stored or matched.
// A present key returns false and a nil error. Any other error is returned.
func (h *sonatypeHandler) putDeliverObject(ctx context.Context, key string, data []byte, contentType string, root bool) (bool, error) {
	var err error
	if root {
		err = h.s3.UploadRootFile(ctx, key, data, contentType)
	} else {
		err = h.s3.UploadFile(ctx, key, data, contentType)
	}
	if err == nil {
		return true, nil
	}
	var present *ObjectPresentError
	if errors.As(err, &present) {
		logger := partnerLog(h.Name())
		logger.Info().Str("key", key).Msg("object already exists and was not replaced")
		return false, nil
	}
	return false, err
}

func refuseSignatureKeys(keys []string) error {
	for _, key := range keys {
		if strings.HasSuffix(key, ".asc") {
			return fmt.Errorf("refusing signature key %s", key)
		}
	}
	return nil
}

func deliveryCoordinates(sbom []byte, rel DeliveryRelease, rem Remediation) (bomCoordinates, error) {
	if len(sbom) == 0 {
		if rel.Ecosystem == "" || rel.ArtifactID == "" || rel.Version == "" {
			return bomCoordinates{}, errors.New("release coordinates are incomplete")
		}
		return bomCoordinates{
			Ecosystem: rel.Ecosystem,
			Namespace: rel.GroupID,
			Name:      rel.ArtifactID,
			Version:   rel.Version,
		}, nil
	}
	coords, err := parseBOMCoordinates(sbom, rem)
	if err != nil {
		return bomCoordinates{}, fmt.Errorf("SBOM coordinates: %w", err)
	}
	if err := validateCoordinates(coords, rem); err != nil {
		return bomCoordinates{}, fmt.Errorf("SBOM coordinates: %w", err)
	}
	return coords, nil
}

func deliveryVEXName(docs DeliveryDocs) (string, error) {
	if docs.VEXFromPulp {
		return sonatypeVEXName(VEXDocument{
			vexCandidate: vexCandidate{
				Filename:  docs.VEXName,
				Timestamp: docs.VEXTimestamp,
				CVEID:     docs.VEXCVEID,
			},
			Data: docs.VEX,
		})
	}
	name := path.Base(docs.VEXName)
	if name == "" || name == "." || name == "/" {
		return "", errors.New("vex name is empty")
	}
	if strings.HasSuffix(name, ".asc") {
		return "", fmt.Errorf("refusing signature key %s", name)
	}
	return name, nil
}

func (h *sonatypeHandler) Status() map[string]interface{} {
	cfg := config.Get().SonatypeBridge
	// Never include S3 credentials in this response.
	return map[string]interface{}{
		"enabled":          cfg.Enabled,
		"s3_url":           cfg.S3.URL,
		"s3_bucket":        cfg.S3.Name,
		"s3_region":        cfg.S3.Region,
		"registry_url":     cfg.RegistryURL,
		"registry_osv_url": cfg.RegistryOSVURL,
		"registry_vex_url": cfg.RegistryVEXURL,
	}
}

type sonatypeHealthResponse struct {
	Healthy  bool          `json:"healthy"`
	S3       serviceHealth `json:"s3"`
	Registry serviceHealth `json:"registry"`
}

// Health probes the partner S3 bucket and the Lightwell registry.
func (h *sonatypeHandler) Health(ctx context.Context) (bool, interface{}) {
	s3Err := h.s3.Ping(ctx)
	registryErr := h.registry.Ping(ctx)

	healthy := s3Err == nil && registryErr == nil
	return healthy, sonatypeHealthResponse{
		Healthy:  healthy,
		S3:       newServiceHealth(s3Err),
		Registry: newServiceHealth(registryErr),
	}
}

// sonatypeVEXName returns the delivered VEX filename: "{cveID}-{utc}.bom.json"
// for a single-CVE document, "{utc}.bom.json" for a multi-CVE one.
func sonatypeVEXName(doc VEXDocument) (string, error) {
	if doc.CVEID == "" {
		return bundledVEXObjectName(doc.Timestamp)
	}
	return vexObjectName(doc.CVEID, doc.Timestamp)
}

// vexObjectName builds the delivered single-CVE VEX filename
// "{cveID}-{full-UTC-timestamp}.bom.json" from the ISO-8601 build timestamp,
// normalized to UTC.
func vexObjectName(cveID, timestamp string) (string, error) {
	utcTimestamp, err := vexTimestamp(timestamp)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s-%s.bom.json", cveID, utcTimestamp), nil
}

// bundledVEXObjectName builds the delivered multi-CVE VEX filename
// "{full-UTC-timestamp}.bom.json" from the ISO-8601 build timestamp, normalized to UTC.
func bundledVEXObjectName(timestamp string) (string, error) {
	utcTimestamp, err := vexTimestamp(timestamp)
	if err != nil {
		return "", err
	}
	return utcTimestamp + ".bom.json", nil
}

func vexTimestamp(timestamp string) (string, error) {
	t, err := time.Parse(time.RFC3339, timestamp)
	if err != nil {
		return "", fmt.Errorf("parse VEX timestamp %q: %w", timestamp, err)
	}
	return t.UTC().Format(time.RFC3339Nano), nil
}
