package jfrog_bridge

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/rs/zerolog"
)

// deliverOutDir, when set, makes Handler write object keys under that
// directory and skip the partner client.
var deliverOutDir string

// ArtifactFile is one ecosystem artifact. The name is the object entry name.
type ArtifactFile struct {
	Name string
	Data []byte
}

// AssembledFile is one object a partner delivery uploads.
type AssembledFile struct {
	Key         string
	Data        []byte
	ContentType string
}

// DeliveryRelease is one release the backfill asks a partner to deliver.
type DeliveryRelease struct {
	Purl        string
	GroupID     string
	ArtifactID  string
	Version     string
	BaseVersion string
	Ecosystem   string
	CVEsFixed   []string
	Checksums   map[string]string
}

// DeliveryDocs is the document set for one release. It has no signature and no OSV file.
type DeliveryDocs struct {
	Files        []ArtifactFile
	SBOM         []byte
	VEX          []byte
	VEXName      string
	VEXTimestamp string
	VEXCVEID     string
	VEXFromPulp  bool
}

// Deliverer uploads one resolved release. Partners that do not implement it
// are not available to the backfill.
type Deliverer interface {
	Deliver(ctx context.Context, release DeliveryRelease, docs DeliveryDocs) ([]string, error)
}

// Handler builds the named partner. A partner with no Deliver fails with
// "partner delivery is not enabled" before the partner client is opened.
func Handler(name string) (PartnerHandler, error) {
	p, ok := lookupPartner(name)
	if !ok {
		return nil, fmt.Errorf("unknown partner %q", name)
	}
	if !p.supportsDelivery {
		return nil, errors.New("partner delivery is not enabled")
	}
	h, err := p.newHandler()
	if err != nil {
		return nil, err
	}
	if _, ok := h.(Deliverer); !ok {
		return nil, errors.New("partner delivery is not enabled")
	}
	return h, nil
}

// Assemble returns the objects for one partner delivery.
// A partner with no assemble function returns "partner delivery is not enabled".
func Assemble(name string, ctx context.Context, rel DeliveryRelease, docs DeliveryDocs) ([]AssembledFile, error) {
	p, ok := lookupPartner(name)
	if !ok {
		return nil, fmt.Errorf("unknown partner %q", name)
	}
	if p.assemble == nil {
		return nil, errors.New("partner delivery is not enabled")
	}
	return p.assemble(ctx, rel, docs)
}

// DeliveryEnabled reports whether the named partner implements Deliver.
// It does not open a partner client.
func DeliveryEnabled(name string) error {
	p, ok := lookupPartner(name)
	if !ok {
		return fmt.Errorf("unknown partner %q", name)
	}
	if !p.supportsDelivery {
		return errors.New("partner delivery is not enabled")
	}
	return nil
}

// PartnerLog returns the content-bridge logger for one partner.
func PartnerLog(partner string) zerolog.Logger {
	return partnerLog(partner)
}

// SetDeliverOut selects a directory for object keys. An empty dir uses the partner client.
func SetDeliverOut(dir string) {
	deliverOutDir = dir
}

// UseCatalogRegistry writes the selected catalog bases into the partner config,
// including empty values.
func UseCatalogRegistry(partnerName, artifact, osv, vex string) error {
	p, ok := lookupPartner(partnerName)
	if !ok {
		return fmt.Errorf("unknown partner %q", partnerName)
	}
	if p.setRegistry == nil {
		return errors.New("partner delivery is not enabled")
	}
	if !config.LoadedConfig.Loaded {
		return errors.New("config is not loaded")
	}
	p.setRegistry(artifact, osv, vex)
	return nil
}

// OpenRegistry returns a registry client for the catalog bases. It uses
// clients.lightwell basic auth.
func OpenRegistry(registryURL, osvURL, vexURL string) RegistryClient {
	retries := 3
	timeout := 100
	var user, pass string
	if config.LoadedConfig.Loaded {
		cfg := config.Get()
		if cfg.SonatypeBridge.MaxRetries > 0 {
			retries = cfg.SonatypeBridge.MaxRetries
		}
		if cfg.SonatypeBridge.RequestTimeout > 0 {
			timeout = cfg.SonatypeBridge.RequestTimeout
		}
		user = cfg.Clients.Lightwell.Username
		pass = cfg.Clients.Lightwell.Password
	}
	return newRegistryClient(registryConfig{
		RegistryURL:      registryURL,
		RegistryOSVURL:   osvURL,
		RegistryVEXURL:   vexURL,
		MaxRetries:       retries,
		RequestTimeout:   timeout,
		RegistryUsername: user,
		RegistryPassword: pass,
	})
}

// VerifyJARChecksum compares the fetched JAR digest with the release checksum map.
func VerifyJARChecksum(filename, actualSHA256 string, checksums map[string]string) error {
	return verifyJARChecksum(filename, actualSHA256, checksums)
}

// SBOMSerialNumber returns the CycloneDX serialNumber.
func SBOMSerialNumber(data []byte) (string, error) {
	return sbomSerialNumber(data)
}

// SBOMTimestamp returns the SBOM metadata timestamp.
func SBOMTimestamp(data []byte) time.Time {
	return sbomTimestamp(data)
}
