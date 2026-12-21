package backfill

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/content-services/content-sources-backend/pkg/jfrog_bridge"
	"github.com/package-url/packageurl-go"
)

type ecosystem interface {
	PackageName(group, name string) string
	Purl(group, name, version string) string
	GAV(group, name, version string) string
	GroupID(group, name string) string
	ArtifactID(group, name string) string
	Checksums(ctx context.Context, rel Release) (map[string]string, error)
	Artifacts(ctx context.Context, rel Release) ([]jfrog_bridge.ArtifactFile, error)
	SBOM(ctx context.Context, rel Release) ([]byte, error)
	VEX(ctx context.Context, rel Release, sbom []byte) (vexFile, error)
}

type vexFile struct {
	Name      string
	Timestamp string
	CVEID     string
	Data      []byte
}

var sourceBuilders = map[string]func(catalogRow) ecosystem{
	"maven": newMavenSource,
}

func newEcosystem(row catalogRow) (ecosystem, error) {
	build, ok := sourceBuilders[row.Ecosystem]
	if !ok {
		return nil, errors.New("ecosystem is not enabled")
	}
	return build(row), nil
}

type mavenSource struct {
	artifact string
	osv      string
	vex      string
	reg      jfrog_bridge.RegistryClient
}

func newMavenSource(row catalogRow) ecosystem {
	return &mavenSource{
		artifact: row.artifactBase(),
		osv:      row.osvBase(),
		vex:      row.vexBase(),
	}
}

func (m *mavenSource) client() jfrog_bridge.RegistryClient {
	if m.reg == nil {
		m.reg = jfrog_bridge.OpenRegistry(m.artifact, m.osv, m.vex)
	}
	return m.reg
}

func (m *mavenSource) PackageName(group, name string) string {
	if group != "" {
		return group + ":" + name
	}
	return name
}

func (m *mavenSource) GroupID(group, name string) string {
	if group != "" {
		return group
	}
	g, _, ok := strings.Cut(name, ":")
	if ok {
		return g
	}
	return ""
}

func (m *mavenSource) ArtifactID(group, name string) string {
	if group != "" {
		return name
	}
	_, artifact, ok := strings.Cut(name, ":")
	if ok {
		return artifact
	}
	return name
}

func (m *mavenSource) Purl(group, name, version string) string {
	p := packageurl.NewPackageURL("maven", m.GroupID(group, name), m.ArtifactID(group, name), version, nil, "")
	return p.ToString()
}

func (m *mavenSource) GAV(group, name, version string) string {
	return m.GroupID(group, name) + ":" + m.ArtifactID(group, name) + ":" + version
}

func (m *mavenSource) Checksums(ctx context.Context, rel Release) (map[string]string, error) {
	sum, err := m.client().FetchJARSHA256(ctx, rel.GroupID, rel.ArtifactID, rel.Version)
	if err != nil {
		return nil, err
	}
	if sum == "" {
		return nil, nil
	}
	name := fmt.Sprintf("%s-%s.jar", rel.ArtifactID, rel.Version)
	return map[string]string{name: sum}, nil
}

func (m *mavenSource) Artifacts(ctx context.Context, rel Release) ([]jfrog_bridge.ArtifactFile, error) {
	c := m.client()
	jarName := fmt.Sprintf("%s-%s.jar", rel.ArtifactID, rel.Version)
	jar, sum, err := c.FetchJAR(ctx, rel.GroupID, rel.ArtifactID, rel.Version)
	if err != nil {
		return nil, err
	}
	if len(rel.Checksums) > 0 {
		if err := jfrog_bridge.VerifyJARChecksum(jarName, sum, rel.Checksums); err != nil {
			return nil, err
		}
	}
	pomName := fmt.Sprintf("%s-%s.pom", rel.ArtifactID, rel.Version)
	pom, err := c.FetchPOM(ctx, rel.GroupID, rel.ArtifactID, rel.Version)
	if err != nil {
		return nil, err
	}
	files := []jfrog_bridge.ArtifactFile{
		{Name: jarName, Data: jar},
		{Name: pomName, Data: pom},
	}
	for _, classifier := range []string{"sources", "javadoc"} {
		data, err := c.FetchClassifier(ctx, rel.GroupID, rel.ArtifactID, rel.Version, classifier)
		if err != nil {
			return nil, err
		}
		if len(data) == 0 {
			continue
		}
		files = append(files, jfrog_bridge.ArtifactFile{
			Name: fmt.Sprintf("%s-%s-%s.jar", rel.ArtifactID, rel.Version, classifier),
			Data: data,
		})
	}
	return files, nil
}

func (m *mavenSource) SBOM(ctx context.Context, rel Release) ([]byte, error) {
	body, err := m.client().FetchSBOMBody(ctx, rel.GroupID, rel.ArtifactID, rel.Version)
	if jfrog_bridge.IsNotFound(err) {
		return nil, nil
	}
	return body, err
}

func (m *mavenSource) VEX(ctx context.Context, rel Release, sbom []byte) (vexFile, error) {
	serial, err := jfrog_bridge.SBOMSerialNumber(sbom)
	if err != nil {
		return vexFile{}, err
	}
	doc, err := m.client().FetchVEX(ctx, rel.CVEsFixed, rel.GroupID, rel.ArtifactID, rel.Version, serial, jfrog_bridge.SBOMTimestamp(sbom))
	if err != nil {
		if jfrog_bridge.IsNotFound(err) || vexAbsent(err) {
			return vexFile{}, nil
		}
		return vexFile{}, err
	}
	return vexFile{
		Name:      doc.Filename,
		Timestamp: doc.Timestamp,
		CVEID:     doc.CVEID,
		Data:      doc.Data,
	}, nil
}

func vexAbsent(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "no VEX file") || strings.Contains(msg, "no document matches")
}
