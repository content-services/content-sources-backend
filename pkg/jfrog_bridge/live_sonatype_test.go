//go:build integration

package jfrog_bridge

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sonatypeCleanupEnv opts in to deleting the objects a publish test is about
// to upload, so a previous run (or the other publish test) cannot cause an
// "already exists with different content" conflict.
const sonatypeCleanupEnv = "SONATYPE_LIVE_TEST_CLEANUP"

// The partner bucket disallows overwrites: re-running the same test is safe
// (identical content is treated as already delivered), but
// TestLocalPublish_SonatypeSpringCore and TestLivePublish_SonatypeSpringCore
// upload different SBOMs to the same keys. Run them with
// SONATYPE_LIVE_TEST_CLEANUP=true so each one first deletes the exact keys it
// is about to upload. Only use that against a test bucket.

// TestLocalPublish_SonatypeSpringCore runs the full Sonatype pipeline against
// the S3 bucket configured in sonatype_bridge.s3, using local testdata for the
// registry (JAR, POM, OSV) plus a test SBOM, signature, and VEX document.
//
// Prerequisites:
//   - sonatype_bridge.s3 name, region, access_key and secret_key set in
//     config.yaml or via SONATYPE_BRIDGE_S3_* env vars
//   - testdata fixtures in place (JAR, POM, OSV)
//   - optionally SONATYPE_LIVE_TEST_CLEANUP=true (see above)
//
// Run:
//
//	SONATYPE_LIVE_TEST_CLEANUP=true go test -tags integration ./pkg/jfrog_bridge/ -run TestLocalPublish_SonatypeSpringCore -v
func TestLocalPublish_SonatypeSpringCore(t *testing.T) {
	cfg := sonatypeLiveConfig(t)

	jarPath := testdataPath("registry", "org", "springframework",
		"spring-core", "5.3.18.rhlw-00003", "spring-core-5.3.18.rhlw-00003.jar")
	if _, err := os.Stat(jarPath); os.IsNotExist(err) {
		t.Skip("JAR fixture not found; skipping")
	}
	jarData, err := os.ReadFile(jarPath)
	require.NoError(t, err)

	pomData := readSpringPOM(t)

	registryServer := httptest.NewServer(pipelineRegistryHandler(jarData, pomData, testSBOMBody, testASCBody))
	defer registryServer.Close()

	osvServer := httptest.NewServer(pipelineOSVHandler())
	defer osvServer.Close()

	registry := &httpRegistryClient{
		httpClient:  registryServer.Client(),
		registryURL: registryServer.URL,
		osvURL:      osvServer.URL,
		vexURL:      osvServer.URL,
		maxRetries:  0,
	}

	uploader, err := newS3Uploader(cfg)
	require.NoError(t, err)
	handler := newSonatypeHandler(registry, uploader)

	rem := springRemediation()
	ctx := context.Background()

	keys := sonatypeExpectedKeys(t, ctx, registry, rem)
	cleanupSonatypeDelivery(t, ctx, cfg, keys)

	t.Log("pipeline: fetch(local testdata) -> SBOM+VEX -> upload(S3) -> verify")
	err = handler.Process(ctx, rem)
	require.NoError(t, err)

	verifySonatypeDelivery(t, ctx, uploader, keys)
	t.Logf("pipeline completed; delivered to bucket %s", cfg.S3Bucket)
}

// TestLivePublish_SonatypeSpringCore runs the full end-to-end Sonatype
// pipeline: fetches JAR, POM, SBOM, SBOM signature, OSV records, and VEX from
// the real Lightwell registry on packages.redhat.com, then uploads to the S3
// bucket configured in sonatype_bridge.s3.
//
// Prerequisites:
//   - sonatype_bridge.s3 name, region, access_key and secret_key set in
//     config.yaml or via SONATYPE_BRIDGE_S3_* env vars
//   - clients.lightwell.username and password set in config.yaml
//   - the remediated Maven repository contains the SBOM and its .asc
//   - the OSV file repository contains the matching VEX
//   - optionally SONATYPE_LIVE_TEST_CLEANUP=true (see above)
//
// Run:
//
//	SONATYPE_LIVE_TEST_CLEANUP=true go test -tags integration ./pkg/jfrog_bridge/ -run TestLivePublish_SonatypeSpringCore -v
func TestLivePublish_SonatypeSpringCore(t *testing.T) {
	cfg := sonatypeLiveConfig(t)
	requireLightwellCredentials(t, cfg)

	registry := newRegistryClient(cfg.registryConfig)
	uploader, err := newS3Uploader(cfg)
	require.NoError(t, err)
	handler := newSonatypeHandler(registry, uploader)

	rem := springRemediation()
	ctx := context.Background()

	keys := sonatypeExpectedKeys(t, ctx, registry, rem)
	cleanupSonatypeDelivery(t, ctx, cfg, keys)

	t.Log("pipeline: fetch(packages.redhat.com) -> SBOM+VEX -> upload(S3) -> verify")
	err = handler.Process(ctx, rem)
	require.NoError(t, err)

	verifySonatypeDelivery(t, ctx, uploader, keys)
	t.Logf("pipeline completed; delivered to bucket %s", cfg.S3Bucket)
}

// TestLiveHealth_Sonatype probes the configured S3 bucket and the real
// Lightwell registry without uploading anything, so it is safe to re-run.
//
// Prerequisites:
//   - sonatype_bridge.s3 name, region, access_key and secret_key set in
//     config.yaml or via SONATYPE_BRIDGE_S3_* env vars
//   - clients.lightwell.username and password set in config.yaml
//
// Run:
//
//	go test -tags integration ./pkg/jfrog_bridge/ -run TestLiveHealth_Sonatype -v
func TestLiveHealth_Sonatype(t *testing.T) {
	cfg := sonatypeLiveConfig(t)
	requireLightwellCredentials(t, cfg)

	uploader, err := newS3Uploader(cfg)
	require.NoError(t, err)
	handler := newSonatypeHandler(newRegistryClient(cfg.registryConfig), uploader)

	healthy, body := handler.Health(context.Background())
	resp, ok := body.(sonatypeHealthResponse)
	require.True(t, ok, "unexpected health response type %T", body)

	assert.True(t, resp.S3.Reachable, "S3 unreachable: %s", resp.S3.Error)
	assert.True(t, resp.Registry.Reachable, "registry unreachable: %s", resp.Registry.Error)
	assert.True(t, healthy)
	assert.True(t, resp.Healthy)
}

// sonatypeLiveConfig loads the Sonatype bridge config and skips the test when
// the partner S3 settings are incomplete.
func sonatypeLiveConfig(t *testing.T) sonatypeConfig {
	t.Helper()
	cfg := loadSonatypeConfig()
	if err := cfg.validateS3(); err != nil {
		t.Skipf("%v; skipping", err)
	}
	return cfg
}

func requireLightwellCredentials(t *testing.T, cfg sonatypeConfig) {
	t.Helper()
	if cfg.RegistryUsername == "" || cfg.RegistryPassword == "" {
		t.Skip("clients.lightwell credentials not set; skipping")
	}
	if cfg.RegistryURL == "" {
		t.Skip("sonatype_bridge.registry_url not set; skipping")
	}
}

// sonatypeKeys holds the bucket keys a Sonatype delivery writes.
type sonatypeKeys struct {
	// folder is the artifact version folder (with trailing slash).
	folder string
	// all are the exact object keys the pipeline uploads.
	all []string
}

// sonatypeExpectedKeys derives the delivered object keys the same way the
// pipeline does, without uploading anything.
func sonatypeExpectedKeys(t *testing.T, ctx context.Context, registry RegistryClient, rem Remediation) sonatypeKeys {
	t.Helper()

	sbomData, _, err := registry.FetchSBOM(ctx, rem.GroupID, rem.ArtifactID, rem.Version)
	require.NoError(t, err)
	serial, err := sbomSerialNumber(sbomData)
	require.NoError(t, err)
	vexDoc, err := registry.FetchVEX(ctx, dedupeStrings(rem.CVEsFixed), rem.GroupID, rem.ArtifactID, rem.Version, serial, sbomTimestamp(sbomData))
	require.NoError(t, err)
	vexName, err := sonatypeVEXName(vexDoc)
	require.NoError(t, err)
	coords, err := parseBOMCoordinates(sbomData, rem)
	require.NoError(t, err)

	base := bundleBasePath(coords)
	keyBase := fmt.Sprintf("%s/%s-%s", base, coords.Name, coords.Version)
	return sonatypeKeys{
		folder: base + "/",
		all: []string{
			keyBase + ".zip",
			keyBase + ".bom.json",
			keyBase + ".bom.json.asc",
			vexDir + "/" + vexName,
		},
	}
}

// verifySonatypeDelivery checks that every expected key exists in the bucket.
func verifySonatypeDelivery(t *testing.T, ctx context.Context, uploader S3Uploader, keys sonatypeKeys) {
	t.Helper()
	for _, key := range keys.all {
		assert.NoError(t, uploader.VerifyDelivery(ctx, key), "object %s not found in bucket", key)
		t.Logf("verified s3 object: %s", key)
	}
}

// newLiveS3Client builds an S3 client from the bridge configuration only,
// mirroring newS3Uploader so ambient AWS settings are never used.
func newLiveS3Client(cfg sonatypeConfig) *s3.Client {
	opts := s3.Options{
		Region:       cfg.S3Region,
		Credentials:  aws.NewCredentialsCache(credentials.NewStaticCredentialsProvider(cfg.S3AccessKey, cfg.S3SecretKey, "")),
		HTTPClient:   &http.Client{Timeout: time.Duration(cfg.RequestTimeout) * time.Second},
		UsePathStyle: cfg.S3UsePathStyle,
	}
	if cfg.S3URL != "" {
		opts.BaseEndpoint = aws.String(cfg.S3URL)
	}
	return s3.New(opts)
}

// cleanupSonatypeDelivery deletes the exact keys the next publish will
// upload, so existing objects cannot fail the test. It only runs when
// SONATYPE_LIVE_TEST_CLEANUP=true. It lists the artifact folder and the VEX
// object first, logs what it finds, and fails the test if a delete is denied.
func cleanupSonatypeDelivery(t *testing.T, ctx context.Context, cfg sonatypeConfig, keys sonatypeKeys) {
	t.Helper()

	if os.Getenv(sonatypeCleanupEnv) != "true" {
		t.Logf("cleanup disabled; set %s=true to delete existing objects before publishing", sonatypeCleanupEnv)
		return
	}

	client := newLiveS3Client(cfg)
	vexKey := keys.all[len(keys.all)-1]

	existing := map[string]int64{}
	for _, prefix := range []string{keys.folder, vexKey} {
		t.Logf("listing s3://%s/%s", cfg.S3Bucket, prefix)
		pager := s3.NewListObjectsV2Paginator(client, &s3.ListObjectsV2Input{
			Bucket: aws.String(cfg.S3Bucket),
			Prefix: aws.String(prefix),
		})
		for pager.HasMorePages() {
			page, err := pager.NextPage(ctx)
			require.NoError(t, err, "list s3://%s/%s", cfg.S3Bucket, prefix)
			for _, obj := range page.Contents {
				existing[aws.ToString(obj.Key)] = aws.ToInt64(obj.Size)
				t.Logf("  existing: %s (%d bytes)", aws.ToString(obj.Key), aws.ToInt64(obj.Size))
			}
		}
	}

	var toDelete []types.ObjectIdentifier
	for _, key := range keys.all {
		if _, ok := existing[key]; ok {
			toDelete = append(toDelete, types.ObjectIdentifier{Key: aws.String(key)})
		}
	}
	if len(existing) == 0 {
		t.Log("no existing objects found; nothing to delete")
	}
	for key := range existing {
		if !containsString(keys.all, key) {
			t.Logf("  keeping (not part of this delivery): %s", key)
		}
	}
	if len(toDelete) == 0 {
		return
	}

	for _, id := range toDelete {
		t.Logf("about to delete: s3://%s/%s", cfg.S3Bucket, aws.ToString(id.Key))
	}
	out, err := client.DeleteObjects(ctx, &s3.DeleteObjectsInput{
		Bucket: aws.String(cfg.S3Bucket),
		Delete: &types.Delete{Objects: toDelete, Quiet: aws.Bool(true)},
	})
	require.NoError(t, err, "cleanup: delete objects from s3://%s", cfg.S3Bucket)
	for _, e := range out.Errors {
		t.Errorf("cleanup: delete %s failed: %s: %s", aws.ToString(e.Key), aws.ToString(e.Code), aws.ToString(e.Message))
	}
	if t.Failed() {
		t.FailNow()
	}
	t.Logf("deleted %d object(s)", len(toDelete))
}

func containsString(values []string, target string) bool {
	for _, v := range values {
		if v == target {
			return true
		}
	}
	return false
}
