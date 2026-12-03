package scan

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"unicode/utf8"
)

// MaxFileBytes is the largest file File scans. Larger files are not scanned, so
// scanning stays fast and its memory bounded during an upload request.
const MaxFileBytes = 10 * 1024 * 1024

// File scan statuses.
const (
	// StatusScanned means all of the file's content was scanned.
	StatusScanned = "scanned"
	// StatusPartiallyScanned means a plain tar was scanned, but some of its
	// members were skipped because they are not UTF-8 text.
	StatusPartiallyScanned = "partially_scanned"
	// StatusNotScanned means none of the file was scanned. Reason says why.
	StatusNotScanned = "not_scanned"
)

// Reasons a file is not scanned.
const (
	// ReasonTooLarge means the file is larger than MaxFileBytes.
	ReasonTooLarge = "too_large"
	// ReasonCompressed means the file is a compressed file or archive, such as
	// gzip or zip, whose content is not read.
	ReasonCompressed = "compressed"
	// ReasonBinary means the file is neither UTF-8 text nor a plain tar.
	ReasonBinary = "binary"
)

// FileResult is the outcome of scanning one file.
type FileResult struct {
	// Status is StatusScanned, StatusPartiallyScanned, or StatusNotScanned.
	Status string
	// Reason says why a file was not scanned. It is empty unless Status is
	// StatusNotScanned.
	Reason string
	// Stats counts the findings in the scanned content. It is nil when the file
	// was not scanned.
	Stats Stats
}

// File counts the findings in an uploaded file of the given size, read from r.
//
// Only two kinds of file are scanned: UTF-8 text, and plain uncompressed tar
// archives. The findings in all the UTF-8 text members of a tar are added up
// into one result, and members that are not UTF-8 text are skipped, which makes
// the result partial. Symlinks, directories, and other members without content
// are ignored. Compressed files and archives, other binary files, and files
// larger than MaxFileBytes are not scanned. The file type is decided by its
// content, not its name.
func File(r io.Reader, size int64) (FileResult, error) {
	if size > MaxFileBytes {
		return notScanned(ReasonTooLarge), nil
	}
	data, err := io.ReadAll(io.LimitReader(r, MaxFileBytes+1))
	if err != nil {
		return FileResult{}, err
	}
	if len(data) > MaxFileBytes {
		return notScanned(ReasonTooLarge), nil
	}
	switch {
	case isCompressed(data):
		return notScanned(ReasonCompressed), nil
	case isTar(data):
		return scanTar(data), nil
	case isText(data):
		sc := newScanner()
		sc.mask(string(data))
		return FileResult{Status: StatusScanned, Stats: sc.stats}, nil
	default:
		return notScanned(ReasonBinary), nil
	}
}

func notScanned(reason string) FileResult {
	return FileResult{Status: StatusNotScanned, Reason: reason}
}

// scanTar adds up the findings in the UTF-8 text members of a plain tar. A tar
// that cannot be read to its end is partial: the members read before the error
// are counted.
//
// The logical size of a member can be far larger than the tar itself, since
// sparse members are expanded with zeros when read, so at most MaxFileBytes of
// member content is read in total. Members that do not fit are skipped, which
// makes the result partial.
func scanTar(data []byte) FileResult {
	sc := newScanner()
	partial := false
	remaining := int64(MaxFileBytes)
	tr := tar.NewReader(bytes.NewReader(data))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			partial = true
			break
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		if hdr.Size > remaining {
			partial = true
			continue
		}
		body, err := io.ReadAll(io.LimitReader(tr, remaining+1))
		if err != nil || int64(len(body)) > remaining {
			partial = true
			break
		}
		remaining -= int64(len(body))
		if isCompressed(body) || !isText(body) {
			partial = true
			continue
		}
		sc.mask(string(body))
	}
	status := StatusScanned
	if partial {
		status = StatusPartiallyScanned
	}
	return FileResult{Status: status, Stats: sc.stats}
}

// isText reports whether data is UTF-8 text: valid UTF-8 without NUL bytes,
// which text never holds and UTF-16 and binary formats almost always do.
func isText(data []byte) bool {
	return utf8.Valid(data) && bytes.IndexByte(data, 0) < 0
}

// isTar reports whether data starts with a POSIX or GNU tar header, which holds
// the "ustar" magic at offset 257. Pre-POSIX tars without the magic are treated
// as binary.
func isTar(data []byte) bool {
	const magicOffset = 257
	return len(data) >= 512 && bytes.HasPrefix(data[magicOffset:], []byte("ustar"))
}

// compressedSignatures are the leading bytes of compressed files and archives.
var compressedSignatures = [][]byte{
	{0x1F, 0x8B},                       // gzip
	{0x1F, 0x9D},                       // compress (.Z)
	[]byte("PK\x03\x04"),               // zip, and jar, whl, docx and other zip formats
	[]byte("PK\x05\x06"),               // empty zip
	[]byte("PK\x07\x08"),               // spanned zip
	{0xFD, '7', 'z', 'X', 'Z', 0x00},   // xz
	{0x28, 0xB5, 0x2F, 0xFD},           // zstd
	{'7', 'z', 0xBC, 0xAF, 0x27, 0x1C}, // 7z
	[]byte("Rar!\x1A\x07"),             // rar
	{0x04, 0x22, 0x4D, 0x18},           // lz4
	[]byte("LZIP"),                     // lzip
}

// bzip2BlockMagic and bzip2EndMagic follow the "BZh<level>" header of a bzip2
// stream. The header alone is plain ASCII that a text file could start with.
var (
	bzip2BlockMagic = []byte{0x31, 0x41, 0x59, 0x26, 0x53, 0x59}
	bzip2EndMagic   = []byte{0x17, 0x72, 0x45, 0x38, 0x50, 0x90}
)

// isCompressed reports whether data starts with the signature of a compressed
// file or archive.
func isCompressed(data []byte) bool {
	for _, sig := range compressedSignatures {
		if bytes.HasPrefix(data, sig) {
			return true
		}
	}
	if len(data) >= 10 && bytes.HasPrefix(data, []byte("BZh")) && data[3] >= '1' && data[3] <= '9' {
		rest := data[4:10]
		return bytes.Equal(rest, bzip2BlockMagic) || bytes.Equal(rest, bzip2EndMagic)
	}
	return false
}
