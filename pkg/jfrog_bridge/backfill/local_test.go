package backfill

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
}

func TestLoadDirDropObjects(t *testing.T) {
	root := t.TempDir()
	const (
		sbomBody = `{"whole":"sbom-bytes"}`
		vexBody  = `{"vulnerabilities":[{"id":"CVE-2024-11111"}]}`
	)
	writeFile(t, filepath.Join(root, "pulp/java/demo-1.0.0.bom.json"), sbomBody)
	writeFile(t, filepath.Join(root, "pulp/java/demo-1.0.0.bom.json.sha256"), "checksum")
	writeFile(t, filepath.Join(root, "pulp/java/demo-1.0.0.bom.json.asc"), "signature")
	writeFile(t, filepath.Join(root, "pulp/vex/2026-01-01T00:00:00Z.bom.json"), vexBody)
	writeFile(t, filepath.Join(root, dirActionsFile), `{
		"builds":[{
			"module":"pkg:maven/org.example/demo@1.0.0",
			"sbom":{"file":"pulp/java/demo-1.0.0.bom.json","pulp_path":"java/remediated/demo-1.0.0.bom.json"},
			"vex":{"file":"pulp/vex/2026-01-01T00:00:00Z.bom.json","pulp_path":"vex/java/remediated/2026-01-01T00:00:00Z.bom.json"}
		}]
	}`)

	idx, err := loadLocal(root, "")
	require.NoError(t, err)
	doc := idx.winning("pkg:maven/org.example/demo@1.0.0")
	require.NotNil(t, doc)
	assert.Equal(t, []byte(sbomBody), doc.sbom)
	assert.Equal(t, []byte(vexBody), doc.vex)
	assert.True(t, doc.hasSBOM)
	assert.True(t, doc.hasVEX)
	assert.Equal(t, "2026-01-01T00:00:00Z.bom.json", doc.vexName)
}

func TestLoadCorrectionsShapes(t *testing.T) {
	root := t.TempDir()
	classic := "logback-classic-1.5.9.rhlw-00034.bom.json"
	core := "logback-core-1.5.9.rhlw-00034.bom.json"
	buildDir := filepath.Join(root, "logback-1.5.9.rhlw-00034")
	writeFile(t, filepath.Join(buildDir, "corrected/sbom", classic), "classic-sbom")
	writeFile(t, filepath.Join(buildDir, "corrected/sbom", core), "core-sbom")
	writeFile(t, filepath.Join(buildDir, "corrected/sbom", classic+".sha256"), "sidecar")
	writeFile(t, filepath.Join(buildDir, "original/sbom", classic), "original-sbom")
	writeFile(t, filepath.Join(buildDir, "corrected/vex/classic.bom.json"), "classic-vex")
	writeFile(t, filepath.Join(buildDir, "corrected/vex/core.bom.json"), "core-vex")
	writeFile(t, filepath.Join(root, correctionsActionsFile), `{
		"builds":[{
			"build":"logback-1.5.9.rhlw-00034",
			"sbom_replace":[
				{"path":"java/remediated/ch/qos/logback/logback-core/1.5.9.rhlw-00034/`+core+`"},
				{"path":"java/remediated/ch/qos/logback/logback-classic/1.5.9.rhlw-00034/`+classic+`"}
			],
			"vex_add":[
				{"path":"vex/java/remediated/classic.bom.json","module":"ch.qos.logback:logback-classic@1.5.9.rhlw-00034"},
				{"path":"vex/java/remediated/core.bom.json","module":"ch.qos.logback:logback-core@1.5.9.rhlw-00034"}
			]
		}]
	}`)

	group := filepath.Join(root, "group-a")
	guava := "guava-32.0.1.jre-rhlw-00001.bom.json"
	writeFile(t, filepath.Join(group, "corrected/sbom", guava), "guava-sbom")
	writeFile(t, filepath.Join(group, "corrected/vex/guava.bom.json"), "guava-vex")
	writeFile(t, filepath.Join(group, "original/sbom", guava), "old-guava")
	writeFile(t, filepath.Join(group, correctionsActionsFile), `{
		"builds":[{
			"module":"com.google.guava:guava@32.0.1.jre-rhlw-00001",
			"base":{"was":"32.0.1.jre","now":"32.0.1-jre"},
			"sbom_replace":{"path":"java/remediated/com/google/guava/guava/32.0.1.jre-rhlw-00001/`+guava+`"},
			"vex_add":{"path":"vex/java/remediated/guava.bom.json"}
		}]
	}`)

	idx, err := loadLocal("", root)
	require.NoError(t, err)
	classicDoc := idx.winning("pkg:maven/ch.qos.logback/logback-classic@1.5.9.rhlw-00034")
	require.NotNil(t, classicDoc)
	assert.Equal(t, []byte("classic-sbom"), classicDoc.sbom)
	assert.Equal(t, []byte("classic-vex"), classicDoc.vex)
	coreDoc := idx.winning("pkg:maven/ch.qos.logback/logback-core@1.5.9.rhlw-00034")
	require.NotNil(t, coreDoc)
	assert.Equal(t, []byte("core-sbom"), coreDoc.sbom)
	assert.Equal(t, []byte("core-vex"), coreDoc.vex)
	guavaDoc := idx.winning("pkg:maven/com.google.guava/guava@32.0.1.jre-rhlw-00001")
	require.NotNil(t, guavaDoc)
	assert.Equal(t, []byte("guava-sbom"), guavaDoc.sbom)
	assert.NotContains(t, string(guavaDoc.sbom), "32.0.1-jre")
}

func TestCorrectionsMissingHalfReplacesDirDrop(t *testing.T) {
	dir := t.TempDir()
	fixes := t.TempDir()
	writeFile(t, filepath.Join(dir, "sbom.json"), "dir-sbom")
	writeFile(t, filepath.Join(dir, "vex.json"), "dir-vex")
	writeFile(t, filepath.Join(dir, dirActionsFile), `{
		"builds":[{"module":"pkg:maven/org.example/demo@1.0.0","sbom":"sbom.json","vex":"vex.json"}]
	}`)
	writeFile(t, filepath.Join(fixes, "corrected/sbom/demo-1.0.0.bom.json"), "fix-sbom")
	writeFile(t, filepath.Join(fixes, correctionsActionsFile), `{
		"builds":[{
			"module":"org.example:demo@1.0.0",
			"sbom_replace":{"path":"java/remediated/org/example/demo/1.0.0/demo-1.0.0.bom.json"},
			"vex_add":{"path":"vex/java/remediated/missing.bom.json"}
		}]
	}`)

	idx, err := loadLocal(dir, fixes)
	require.NoError(t, err)
	doc := idx.winning("pkg:maven/org.example/demo@1.0.0")
	require.NotNil(t, doc)
	assert.True(t, doc.hasSBOM)
	assert.False(t, doc.hasVEX)
	assert.Equal(t, []byte("fix-sbom"), doc.sbom)
	assert.Empty(t, doc.vex)
}

func TestDuplicateCorrectionStops(t *testing.T) {
	root := t.TempDir()
	body := `{
		"builds":[{
			"module":"org.example:demo@1.0.0",
			"sbom_replace":{"path":"java/demo-1.0.0.bom.json"},
			"vex_add":{"path":"vex/demo.bom.json"}
		}]
	}`
	writeFile(t, filepath.Join(root, "corrected/sbom/demo-1.0.0.bom.json"), "sbom")
	writeFile(t, filepath.Join(root, "corrected/vex/demo.bom.json"), "vex")
	writeFile(t, filepath.Join(root, correctionsActionsFile), body)
	nested := filepath.Join(root, "extra")
	writeFile(t, filepath.Join(nested, "corrected/sbom/demo-1.0.0.bom.json"), "sbom")
	writeFile(t, filepath.Join(nested, "corrected/vex/demo.bom.json"), "vex")
	writeFile(t, filepath.Join(nested, correctionsActionsFile), body)

	_, err := loadLocal("", root)
	require.ErrorContains(t, err, "duplicate correction")
}

func TestCorrectionPathsStayInside(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, correctionsActionsFile), `{
		"builds":[{
			"build":"../outside",
			"module":"org.example:demo@1.0.0",
			"sbom_replace":{"path":"java/demo-1.0.0.bom.json"},
			"vex_add":{"path":"vex/demo.bom.json"}
		}]
	}`)
	_, err := loadLocal("", root)
	require.ErrorContains(t, err, "not a directory name")

	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.json")
	writeFile(t, outside, "secret")
	writeFile(t, filepath.Join(dir, dirActionsFile), `{
		"builds":[{"module":"pkg:maven/org.example/demo@1.0.0","sbom":{"file":"../secret.json"},"vex":{"file":"vex.json"}}]
	}`)
	_, err = loadLocal(dir, "")
	require.ErrorContains(t, err, "escapes")
}

func TestSymlinkOutsideIsRejected(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.bom.json")
	writeFile(t, secret, "secret")
	linkDir := filepath.Join(root, "corrected/sbom")
	require.NoError(t, os.MkdirAll(linkDir, 0o750))
	require.NoError(t, os.Symlink(secret, filepath.Join(linkDir, "demo-1.0.0.bom.json")))
	writeFile(t, filepath.Join(root, "corrected/vex/demo.bom.json"), "vex")
	writeFile(t, filepath.Join(root, correctionsActionsFile), `{
		"builds":[{
			"module":"org.example:demo@1.0.0",
			"sbom_replace":{"path":"java/demo-1.0.0.bom.json"},
			"vex_add":{"path":"vex/demo.bom.json"}
		}]
	}`)
	_, err := loadLocal("", root)
	require.ErrorContains(t, err, "escapes")
}
