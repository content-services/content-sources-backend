package backfill

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/content-services/content-sources-backend/pkg/jfrog_bridge"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMavenChecksumAndArtifacts(t *testing.T) {
	jar := []byte("jar-bytes")
	sum := sha256.Sum256(jar)
	digest := hex.EncodeToString(sum[:])
	var sawSignature bool
	var sources []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".asc") {
			sawSignature = true
			http.NotFound(w, r)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, ".jar.sha256"):
			_, _ = w.Write([]byte(digest + "  demo-1.0.0.jar\n"))
		case strings.HasSuffix(r.URL.Path, "-sources.jar"):
			if sources == nil {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(sources)
		case strings.HasSuffix(r.URL.Path, "-javadoc.jar"):
			http.NotFound(w, r)
		case strings.HasSuffix(r.URL.Path, ".jar"):
			_, _ = w.Write(jar)
		case strings.HasSuffix(r.URL.Path, ".pom"):
			_, _ = w.Write([]byte("<project/>"))
		case strings.HasSuffix(r.URL.Path, ".bom.json"):
			_, _ = w.Write([]byte(`{"bomFormat":"CycloneDX"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	rel := Release{GroupID: "org.example", ArtifactID: "demo", Version: "1.0.0"}
	src := &mavenSource{reg: jfrog_bridge.OpenRegistry(srv.URL, srv.URL, srv.URL)}

	sums, err := src.Checksums(context.Background(), rel)
	require.NoError(t, err)
	assert.Equal(t, digest, sums["demo-1.0.0.jar"])

	rel.Checksums = sums
	files, err := src.Artifacts(context.Background(), rel)
	require.NoError(t, err)
	require.Len(t, files, 2)
	assert.Equal(t, "demo-1.0.0.jar", files[0].Name)
	assert.Equal(t, "demo-1.0.0.pom", files[1].Name)

	sources = []byte("sources")
	files, err = src.Artifacts(context.Background(), rel)
	require.NoError(t, err)
	require.Len(t, files, 3)
	assert.Equal(t, "demo-1.0.0-sources.jar", files[2].Name)

	body, err := src.SBOM(context.Background(), rel)
	require.NoError(t, err)
	assert.Equal(t, []byte(`{"bomFormat":"CycloneDX"}`), body)
	assert.False(t, sawSignature)

	rel.Checksums = map[string]string{"demo-1.0.0.jar": strings.Repeat("ab", 32)}
	_, err = src.Artifacts(context.Background(), rel)
	require.Error(t, err)
}

func TestMavenChecksum404IsEmpty(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	src := &mavenSource{reg: jfrog_bridge.OpenRegistry(srv.URL, srv.URL, srv.URL)}
	sums, err := src.Checksums(context.Background(), Release{GroupID: "org.example", ArtifactID: "demo", Version: "1.0.0"})
	require.NoError(t, err)
	assert.Empty(t, sums)
}

func TestMavenChecksumHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	src := &mavenSource{reg: jfrog_bridge.OpenRegistry(srv.URL, srv.URL, srv.URL)}
	_, err := src.Checksums(context.Background(), Release{GroupID: "org.example", ArtifactID: "demo", Version: "1.0.0"})
	require.Error(t, err)
}
