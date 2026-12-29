package backfill

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/content-services/content-sources-backend/pkg/jfrog_bridge"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stateFixture struct {
	versions   []versionRow
	advisories []advisoryRow
	purls      []string
	statePath  string
}

func newStateFixture(t *testing.T, versionNames ...string) stateFixture {
	t.Helper()
	f := stateFixture{statePath: filepath.Join(t.TempDir(), "sub", "state.json")}
	for _, v := range versionNames {
		f.versions = append(f.versions, version("org.example", "demo", v))
		f.purls = append(f.purls, (&mavenSource{}).Purl("org.example", "demo", v))
	}
	f.advisories = []advisoryRow{advisory("org.example:demo", versionNames, []string{"CVE-2024-11111"})}
	return f
}

func (f stateFixture) input() Input {
	in := remediatedInput()
	in.StateFile = f.statePath
	return in
}

func (f stateFixture) eco() *recordingEco {
	return &recordingEco{sbom: []byte("sbom"), vex: vexFile{Data: publicVEX("CVE-2024-11111"), Name: "v.json"}}
}

func (f stateFixture) run(t *testing.T, in Input, local localIndex, eco ecosystem, partner *recordingPartner) error {
	t.Helper()
	return execute(context.Background(), in, loopServices(f.versions, f.advisories, local, eco, partner))
}

func readState(t *testing.T, path string) stateData {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var data stateData
	require.NoError(t, json.Unmarshal(raw, &data))
	return data
}

func calledPurls(p *recordingPartner) []string {
	var purls []string
	for _, call := range p.calls {
		purls = append(purls, call.Purl)
	}
	return purls
}

func TestStateWrittenOnDelivery(t *testing.T) {
	f := newStateFixture(t, "1.0.0", "2.0.0")
	partner := &recordingPartner{keys: []string{"packages/a.zip"}}
	require.NoError(t, f.run(t, f.input(), localIndex{}, f.eco(), partner))

	data := readState(t, f.statePath)
	assert.Equal(t, "sonatype", data.Partner)
	assert.Equal(t, "lightwell/java/remediated", data.Repository)
	require.Len(t, data.Releases, 2)
	for _, purl := range f.purls {
		rec := data.Releases[purl]
		require.NotNil(t, rec)
		assert.Equal(t, "delivered", rec.Status)
		assert.Equal(t, []string{"packages/a.zip"}, rec.Keys)
		require.NotNil(t, rec.DeliveredAt)
		assert.Equal(t, time.Date(2026, 12, 21, 17, 0, 0, 0, time.UTC), *rec.DeliveredAt)
		assert.Empty(t, rec.Error)
	}
	info, err := os.Stat(f.statePath)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	leftovers, err := filepath.Glob(f.statePath + ".tmp-*")
	require.NoError(t, err)
	assert.Empty(t, leftovers)
}

func TestRerunSkipsDeliveredReleases(t *testing.T) {
	f := newStateFixture(t, "1.0.0", "2.0.0")
	require.NoError(t, f.run(t, f.input(), localIndex{}, f.eco(), &recordingPartner{}))

	buf := captureLog(t)
	eco := f.eco()
	partner := &recordingPartner{}
	require.NoError(t, f.run(t, f.input(), localIndex{}, eco, partner))
	assert.Empty(t, partner.calls)
	assert.Equal(t, 0, eco.checksumCalls)
	assert.Equal(t, 0, eco.sbomCalls)
	assert.Equal(t, 2, strings.Count(buf.String(), `"status":"already-delivered"`))
}

func TestRerunRetriesFailedReleases(t *testing.T) {
	f := newStateFixture(t, "1.0.0", "2.0.0")
	partner := &recordingPartner{errs: []error{errors.New("upload bundle: connection refused"), nil}}
	require.NoError(t, f.run(t, f.input(), localIndex{}, f.eco(), partner))

	data := readState(t, f.statePath)
	assert.Equal(t, "failed", data.Releases[f.purls[0]].Status)
	assert.Contains(t, data.Releases[f.purls[0]].Error, "connection refused")
	assert.Nil(t, data.Releases[f.purls[0]].DeliveredAt)
	assert.Equal(t, "delivered", data.Releases[f.purls[1]].Status)

	retry := &recordingPartner{}
	require.NoError(t, f.run(t, f.input(), localIndex{}, f.eco(), retry))
	assert.Equal(t, []string{f.purls[0]}, calledPurls(retry))

	data = readState(t, f.statePath)
	assert.Equal(t, "delivered", data.Releases[f.purls[0]].Status)
	assert.Empty(t, data.Releases[f.purls[0]].Error)
}

func TestRerunRetriesSkippedReleases(t *testing.T) {
	f := newStateFixture(t, "1.0.0", "2.0.0")
	incomplete := localIndex{byPurl: map[string]*localDoc{
		f.purls[0]: {sbom: []byte("only-sbom"), hasSBOM: true},
		f.purls[1]: {sbom: []byte("sbom-2"), hasSBOM: true, vex: publicVEX("CVE-2024-11111"), hasVEX: true, vexName: "vex.json"},
	}}
	partner := &recordingPartner{}
	require.NoError(t, f.run(t, f.input(), incomplete, f.eco(), partner))
	assert.Equal(t, []string{f.purls[1]}, calledPurls(partner))

	data := readState(t, f.statePath)
	assert.Equal(t, "skipped", data.Releases[f.purls[0]].Status)
	assert.Equal(t, "missing VEX", data.Releases[f.purls[0]].Error)

	complete := localIndex{byPurl: map[string]*localDoc{
		f.purls[0]: {sbom: []byte("sbom-1"), hasSBOM: true, vex: publicVEX("CVE-2024-11111"), hasVEX: true, vexName: "vex.json"},
	}}
	retry := &recordingPartner{}
	require.NoError(t, f.run(t, f.input(), complete, f.eco(), retry))
	assert.Equal(t, []string{f.purls[0]}, calledPurls(retry))
	assert.Equal(t, "delivered", readState(t, f.statePath).Releases[f.purls[0]].Status)
}

func TestFailedStateIsSavedWhenLoopStops(t *testing.T) {
	f := newStateFixture(t, "1.0.0", "2.0.0")
	eco := f.eco()
	eco.sumErr = errors.New("HTTP 500 from sidecar")
	err := f.run(t, f.input(), localIndex{}, eco, &recordingPartner{})
	require.ErrorContains(t, err, "HTTP 500")
	data := readState(t, f.statePath)
	assert.Equal(t, "failed", data.Releases[f.purls[0]].Status)
	assert.Contains(t, data.Releases[f.purls[0]].Error, "HTTP 500")
}

func TestDryRunAndOutDoNotTouchState(t *testing.T) {
	f := newStateFixture(t, "1.0.0")

	dry := f.input()
	dry.Apply = false
	svc := loopServices(f.versions, f.advisories, localIndex{}, f.eco(), &recordingPartner{})
	svc.openHandler = func(string) (jfrog_bridge.PartnerHandler, error) {
		t.Fatal("handler opened")
		return nil, nil
	}
	require.NoError(t, execute(context.Background(), dry, svc))
	assert.NoFileExists(t, f.statePath)

	out := f.input()
	out.Out = t.TempDir()
	partner := &recordingPartner{}
	require.NoError(t, f.run(t, out, localIndex{}, f.eco(), partner))
	assert.Len(t, partner.calls, 1)
	assert.NoFileExists(t, f.statePath)

	require.NoError(t, f.run(t, f.input(), localIndex{}, f.eco(), &recordingPartner{}))
	require.FileExists(t, f.statePath)

	// An existing state must not hide work from a dry run or an --out run.
	partner = &recordingPartner{}
	require.NoError(t, f.run(t, out, localIndex{}, f.eco(), partner))
	assert.Len(t, partner.calls, 1)
	before, err := os.ReadFile(f.statePath)
	require.NoError(t, err)
	partner = &recordingPartner{}
	require.NoError(t, f.run(t, out, localIndex{}, f.eco(), partner))
	after, err := os.ReadFile(f.statePath)
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after))
}

func TestEmptyStateFileDisablesState(t *testing.T) {
	f := newStateFixture(t, "1.0.0")
	in := remediatedInput()
	partner := &recordingPartner{}
	require.NoError(t, f.run(t, in, localIndex{}, f.eco(), partner))
	require.NoError(t, f.run(t, in, localIndex{}, f.eco(), partner))
	assert.Len(t, partner.calls, 2)
}

func TestLimitCountsOnlyAttemptedReleases(t *testing.T) {
	f := newStateFixture(t, "1.0.0", "2.0.0", "3.0.0")
	in := f.input()
	in.Limit = 1

	first := &recordingPartner{}
	require.NoError(t, f.run(t, in, localIndex{}, f.eco(), first))
	assert.Equal(t, []string{f.purls[0]}, calledPurls(first))

	second := &recordingPartner{}
	require.NoError(t, f.run(t, in, localIndex{}, f.eco(), second))
	assert.Equal(t, []string{f.purls[1]}, calledPurls(second))

	third := &recordingPartner{}
	require.NoError(t, f.run(t, in, localIndex{}, f.eco(), third))
	assert.Equal(t, []string{f.purls[2]}, calledPurls(third))
}

func TestReprocessAllProcessesDeliveredAndMerges(t *testing.T) {
	f := newStateFixture(t, "1.0.0", "2.0.0")
	require.NoError(t, f.run(t, f.input(), localIndex{}, f.eco(), &recordingPartner{}))

	in := f.input()
	in.ReprocessAll = true
	in.Limit = 1
	partner := &recordingPartner{errs: []error{errors.New("upload bundle: connection refused")}}
	require.NoError(t, f.run(t, in, localIndex{}, f.eco(), partner))
	assert.Equal(t, []string{f.purls[0]}, calledPurls(partner))

	data := readState(t, f.statePath)
	require.Len(t, data.Releases, 2)
	assert.Equal(t, "failed", data.Releases[f.purls[0]].Status)
	assert.Equal(t, "delivered", data.Releases[f.purls[1]].Status)

	in.Limit = 0
	partner = &recordingPartner{}
	require.NoError(t, f.run(t, in, localIndex{}, f.eco(), partner))
	assert.Equal(t, f.purls, calledPurls(partner))
	data = readState(t, f.statePath)
	assert.Equal(t, "delivered", data.Releases[f.purls[0]].Status)
	assert.Equal(t, "delivered", data.Releases[f.purls[1]].Status)
}

func TestCorruptStateFailsAtStartup(t *testing.T) {
	f := newStateFixture(t, "1.0.0")
	require.NoError(t, os.MkdirAll(filepath.Dir(f.statePath), 0o700))
	require.NoError(t, os.WriteFile(f.statePath, []byte("{not json"), 0o600))

	svc := loopServices(f.versions, f.advisories, localIndex{}, f.eco(), &recordingPartner{})
	svc.credentials = func() { t.Fatal("run continued") }
	svc.fetchVersions = func(context.Context, Input, catalogRow, zerolog.Logger) ([]versionRow, error) {
		t.Fatal("package_versions fetched")
		return nil, nil
	}
	err := execute(context.Background(), f.input(), svc)
	require.ErrorContains(t, err, "is corrupt")
	raw, rerr := os.ReadFile(f.statePath)
	require.NoError(t, rerr)
	assert.Equal(t, "{not json", string(raw))
}

func TestUnwritableStateFailsAtStartup(t *testing.T) {
	f := newStateFixture(t, "1.0.0")
	blocker := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(blocker, nil, 0o600))
	in := f.input()
	in.StateFile = filepath.Join(blocker, "state.json")

	svc := loopServices(f.versions, f.advisories, localIndex{}, f.eco(), &recordingPartner{})
	svc.credentials = func() { t.Fatal("run continued") }
	require.Error(t, execute(context.Background(), in, svc))
}

func TestStateOfAnotherRepositoryFailsAtStartup(t *testing.T) {
	f := newStateFixture(t, "1.0.0")
	require.NoError(t, f.run(t, f.input(), localIndex{}, f.eco(), &recordingPartner{}))

	in := f.input()
	in.Partner = "jfrog"
	partner := &recordingPartner{}
	err := f.run(t, in, localIndex{}, f.eco(), partner)
	require.ErrorContains(t, err, "belongs to sonatype lightwell/java/remediated")
	assert.Empty(t, partner.calls)
}

func TestDirAndCorrectionsMismatchOnlyWarns(t *testing.T) {
	f := newStateFixture(t, "1.0.0", "2.0.0")
	first := f.input()
	first.Dir = filepath.Join(t.TempDir(), "drop-a")
	partner := &recordingPartner{errs: []error{nil, errors.New("upload bundle: connection refused")}}
	require.NoError(t, f.run(t, first, localIndex{}, f.eco(), partner))

	buf := captureLog(t)
	second := f.input()
	second.Dir = filepath.Join(t.TempDir(), "drop-b")
	second.Corrections = filepath.Join(t.TempDir(), "fixes")
	retry := &recordingPartner{}
	require.NoError(t, f.run(t, second, localIndex{}, f.eco(), retry))
	assert.Contains(t, buf.String(), "differ from the run that wrote the state file")
	assert.Equal(t, []string{f.purls[1]}, calledPurls(retry))

	buf2 := captureLog(t)
	require.NoError(t, f.run(t, second, localIndex{}, f.eco(), &recordingPartner{}))
	assert.NotContains(t, buf2.String(), "differ from the run that wrote the state file")
}

func TestParseInputStateFlags(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BRIDGE_BACKFILL_PARTNER", "")
	t.Setenv("BRIDGE_BACKFILL_REPOSITORY", "")
	t.Setenv("BRIDGE_BACKFILL_API_URL", "")
	t.Setenv("BRIDGE_BACKFILL_LIMIT", "")
	t.Setenv("BRIDGE_BACKFILL_APPLY", "")

	base := []string{"--partner", "sonatype", "--repository", "lightwell/java/remediated", "--apply"}
	in, err := ParseInput(base)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(home, ".cache", "content-sources-backfill", "sonatype_lightwell-java-remediated.json"), in.StateFile)
	assert.False(t, in.ReprocessAll)

	in, err = ParseInput(append(base, "--state-file", "custom.json", "--reprocess-all"))
	require.NoError(t, err)
	assert.Equal(t, "custom.json", in.StateFile)
	assert.True(t, in.ReprocessAll)
}
