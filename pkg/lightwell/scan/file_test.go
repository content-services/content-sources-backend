package scan

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const reproducerText = "curl -H 'Authorization: Bearer abcdef0123456789abcdef' http://10.1.2.3/\n# by jsmith@corp.com in /home/jsmith\n"

// reproducerStats are the findings in reproducerText.
var reproducerStats = Stats{CategoryCredential: 1, CategoryIP: 1, CategoryEmail: 1, CategoryPathUser: 1}

func scanBytes(t *testing.T, data []byte) FileResult {
	t.Helper()
	result, err := File(bytes.NewReader(data), int64(len(data)))
	require.NoError(t, err)
	return result
}

type tarMember struct {
	hdr  tar.Header
	body string
}

func regular(name, body string) tarMember {
	return tarMember{hdr: tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))}, body: body}
}

func makeTar(t *testing.T, members ...tarMember) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, m := range members {
		hdr := m.hdr
		require.NoError(t, tw.WriteHeader(&hdr))
		_, err := tw.Write([]byte(m.body))
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())
	return buf.Bytes()
}

func gzipped(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, err := zw.Write(data)
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

func zipped(t *testing.T, name, body string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create(name)
	require.NoError(t, err)
	_, err = w.Write([]byte(body))
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

func TestFileText(t *testing.T) {
	result := scanBytes(t, []byte(reproducerText))
	assert.Equal(t, FileResult{Status: StatusScanned, Stats: reproducerStats}, result)
}

func TestFileTextWithoutFindings(t *testing.T) {
	result := scanBytes(t, []byte("print('hello')\n"))
	assert.Equal(t, StatusScanned, result.Status)
	assert.Empty(t, result.Reason)
	require.NotNil(t, result.Stats)
	assert.Zero(t, result.Stats.Total())
}

func TestFileNotScanned(t *testing.T) {
	cases := []struct {
		name   string
		data   []byte
		reason string
	}{
		{"gzip", gzipped(t, []byte(reproducerText)), ReasonCompressed},
		{"tar.gz", gzipped(t, makeTar(t, regular("poc.sh", reproducerText))), ReasonCompressed},
		{"zip", zipped(t, "poc.sh", reproducerText), ReasonCompressed},
		{"xz", []byte("\xFD7zXZ\x00rest"), ReasonCompressed},
		{"zstd", []byte("\x28\xB5\x2F\xFDrest"), ReasonCompressed},
		{"7z", []byte("7z\xBC\xAF\x27\x1Crest"), ReasonCompressed},
		{"rar", []byte("Rar!\x1A\x07\x00rest"), ReasonCompressed},
		{"bzip2", []byte("BZh91AY&SYrest"), ReasonCompressed},
		{"empty bzip2", []byte("BZh9\x17\x72\x45\x38\x50\x90rest"), ReasonCompressed},
		{"NUL byte", []byte("jsmith@corp.com\x00more"), ReasonBinary},
		{"latin-1", []byte("caf\xE9 jsmith@corp.com"), ReasonBinary},
		{"utf-16", []byte("\xFF\xFEj\x00s\x00@\x00"), ReasonBinary},
		{"elf", []byte("\x7FELF\x02\x01\x01\x00"), ReasonBinary},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := scanBytes(t, tc.data)
			assert.Equal(t, FileResult{Status: StatusNotScanned, Reason: tc.reason}, result)
		})
	}
}

func TestFileTextThatLooksLikeASignature(t *testing.T) {
	// "BZh" and a digit start a bzip2 header, but without the block magic after
	// them this is text.
	result := scanBytes(t, []byte("BZh9 notes from jsmith@corp.com"))
	assert.Equal(t, FileResult{Status: StatusScanned, Stats: Stats{CategoryEmail: 1}}, result)
}

// failingReader fails the test if File reads it.
type failingReader struct{ t *testing.T }

func (r failingReader) Read([]byte) (int, error) {
	r.t.Error("file larger than the scan cap was read")
	return 0, io.EOF
}

func TestFileTooLarge(t *testing.T) {
	result, err := File(failingReader{t}, MaxFileBytes+1)
	require.NoError(t, err)
	assert.Equal(t, FileResult{Status: StatusNotScanned, Reason: ReasonTooLarge}, result)

	// The size is a claim; content beyond the cap is not scanned either.
	data := strings.Repeat("a", MaxFileBytes+1)
	result, err = File(strings.NewReader(data), 10)
	require.NoError(t, err)
	assert.Equal(t, FileResult{Status: StatusNotScanned, Reason: ReasonTooLarge}, result)
}

func TestFileAtScanCap(t *testing.T) {
	data := strings.Repeat("a", MaxFileBytes-len("jsmith@corp.com")) + "jsmith@corp.com"
	result := scanBytes(t, []byte(data))
	assert.Equal(t, FileResult{Status: StatusScanned, Stats: Stats{CategoryEmail: 1}}, result)
}

func TestFileReadError(t *testing.T) {
	_, err := File(io.MultiReader(strings.NewReader("abc"), errReader{}), 10)
	require.EqualError(t, err, "read failed")
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("read failed") }

func TestFileTar(t *testing.T) {
	data := makeTar(t,
		regular("poc/run.sh", reproducerText),
		regular("poc/notes.txt", "contact kbrown@corp.org"),
		regular("poc/empty.txt", ""),
	)
	result := scanBytes(t, data)
	want := Stats{CategoryCredential: 1, CategoryIP: 1, CategoryEmail: 2, CategoryPathUser: 1}
	assert.Equal(t, FileResult{Status: StatusScanned, Stats: want}, result)
}

func TestFileTarIgnoresMembersWithoutContent(t *testing.T) {
	data := makeTar(t,
		tarMember{hdr: tar.Header{Name: "poc/", Typeflag: tar.TypeDir, Mode: 0o755}},
		tarMember{hdr: tar.Header{Name: "poc/home", Typeflag: tar.TypeSymlink, Linkname: "/home/jsmith", Mode: 0o777}},
		regular("poc/run.sh", "echo hi"),
		tarMember{hdr: tar.Header{Name: "poc/run2.sh", Typeflag: tar.TypeLink, Linkname: "poc/run.sh", Mode: 0o644}},
	)
	result := scanBytes(t, data)
	assert.Equal(t, StatusScanned, result.Status)
	assert.Zero(t, result.Stats.Total())
}

func TestFileTarPartiallyScanned(t *testing.T) {
	cases := []struct {
		name   string
		member tarMember
	}{
		{"binary member", regular("poc/exploit", "\x7FELF\x02\x01\x01\x00 jsmith@corp.com")},
		{"non UTF-8 member", regular("poc/latin1.txt", "caf\xE9 jsmith@corp.com")},
		{"nested gzip", regular("poc/inner.gz", string(gzipped(t, []byte("jsmith@corp.com"))))},
		{"nested tar", regular("poc/inner.tar", string(makeTar(t, regular("x.txt", "jsmith@corp.com"))))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data := makeTar(t, regular("poc/run.sh", reproducerText), tc.member)
			result := scanBytes(t, data)
			// Only the text member is counted.
			assert.Equal(t, FileResult{Status: StatusPartiallyScanned, Stats: reproducerStats}, result)
		})
	}
}

func TestFileTruncatedTar(t *testing.T) {
	data := makeTar(t, regular("a.txt", "jsmith@corp.com"), regular("b.txt", strings.Repeat("x", 4096)))
	// Cut into the second member's content.
	result := scanBytes(t, data[:2048])
	assert.Equal(t, FileResult{Status: StatusPartiallyScanned, Stats: Stats{CategoryEmail: 1}}, result)
}
