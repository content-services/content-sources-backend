package backfill

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/package-url/packageurl-go"
)

const (
	dirActionsFile         = "backfill-actions.json"
	correctionsActionsFile = "vex-sbom-actions.json"
)

type localDoc struct {
	sbom    []byte
	vex     []byte
	vexName string
	hasSBOM bool
	hasVEX  bool
}

type localIndex struct {
	byPurl map[string]*localDoc
}

func (idx localIndex) winning(purl string) *localDoc {
	if idx.byPurl == nil {
		return nil
	}
	return idx.byPurl[purl]
}

func (idx localIndex) purls() []string {
	out := make([]string, 0, len(idx.byPurl))
	for purl := range idx.byPurl {
		out = append(out, purl)
	}
	return out
}

func loadLocal(dir, corrections string) (localIndex, error) {
	idx := localIndex{byPurl: map[string]*localDoc{}}
	if dir != "" {
		docs, err := loadActionFiles(dir, dirActionsFile)
		if err != nil {
			return localIndex{}, err
		}
		for purl, doc := range docs {
			idx.byPurl[purl] = doc
		}
	}
	if corrections != "" {
		docs, err := loadActionFiles(corrections, correctionsActionsFile)
		if err != nil {
			return localIndex{}, err
		}
		for purl, doc := range docs {
			idx.byPurl[purl] = doc
		}
	}
	return idx, nil
}

type actionFile struct {
	Builds  []actionBuild `json:"builds"`
	Entries []actionBuild `json:"entries"`
}

type actionBuild struct {
	Module   string `json:"module"`
	Purl     string `json:"purl"`
	SBOM     string `json:"sbom"`
	SBOMPath string `json:"sbom_path"`
	VEX      string `json:"vex"`
	VEXPath  string `json:"vex_path"`
}

func loadActionFiles(root, filename string) (map[string]*localDoc, error) {
	root = filepath.Clean(root)
	info, err := os.Stat(root)
	if err != nil {
		return nil, fmt.Errorf("local directory: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("local directory %s is not a directory", root)
	}
	out := map[string]*localDoc{}
	found := false
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if path != root && (d.Name() == "original" || d.Name() == "osv") {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() != filename {
			return nil
		}
		found = true
		docs, err := readActionFile(root, path)
		if err != nil {
			return err
		}
		for purl, doc := range docs {
			if _, ok := out[purl]; ok {
				continue
			}
			out[purl] = doc
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("%s not found in %s", filename, root)
	}
	return out, nil
}

func readActionFile(root, path string) (map[string]*localDoc, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: path is a walked file under the operator directory
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var file actionFile
	if err := json.Unmarshal(data, &file); err != nil {
		var list []actionBuild
		if errList := json.Unmarshal(data, &list); errList != nil {
			return nil, fmt.Errorf("parse %s: %w", path, err)
		}
		file.Builds = list
	}
	builds := append([]actionBuild{}, file.Builds...)
	builds = append(builds, file.Entries...)
	baseDir := filepath.Dir(path)
	out := map[string]*localDoc{}
	for _, build := range builds {
		raw := build.Module
		if raw == "" {
			raw = build.Purl
		}
		if raw == "" {
			return nil, fmt.Errorf("%s has an entry with no module purl", path)
		}
		purl, err := canonicalPurl(raw)
		if err != nil {
			return nil, err
		}
		if _, ok := out[purl]; ok {
			continue
		}
		doc := &localDoc{}
		sbomPath := firstPath(build.SBOM, build.SBOMPath)
		vexPath := firstPath(build.VEX, build.VEXPath)
		if sbomPath != "" {
			body, ok, err := readInside(root, baseDir, sbomPath)
			if err != nil {
				return nil, err
			}
			if ok {
				doc.sbom = body
				doc.hasSBOM = true
			}
		}
		if vexPath != "" {
			body, ok, err := readInside(root, baseDir, vexPath)
			if err != nil {
				return nil, err
			}
			if ok {
				doc.vex = body
				doc.vexName = filepath.Base(vexPath)
				doc.hasVEX = true
			}
		}
		out[purl] = doc
	}
	return out, nil
}

func firstPath(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func canonicalPurl(raw string) (string, error) {
	parsed, err := packageurl.FromString(raw)
	if err != nil {
		return "", fmt.Errorf("purl %q: %w", raw, err)
	}
	return parsed.ToString(), nil
}

func readInside(root, baseDir, rel string) ([]byte, bool, error) {
	if rel == "" || filepath.IsAbs(rel) {
		return nil, false, fmt.Errorf("path %q escapes the directory", rel)
	}
	full := filepath.Clean(filepath.Join(baseDir, rel))
	root = filepath.Clean(root)
	if full != root && !strings.HasPrefix(full, root+string(os.PathSeparator)) {
		return nil, false, fmt.Errorf("path %q escapes the directory", rel)
	}
	if ignoredPath(root, full) {
		return nil, false, nil
	}
	data, err := os.ReadFile(full) //nolint:gosec // G304: full is constrained to the operator directory
	if err != nil {
		return nil, false, fmt.Errorf("read %s: %w", rel, err)
	}
	return data, true, nil
}

func ignoredPath(root, full string) bool {
	base := filepath.Base(full)
	if strings.HasSuffix(base, ".asc") || isChecksumSidecar(base) {
		return true
	}
	rel, err := filepath.Rel(root, full)
	if err != nil {
		return true
	}
	for _, seg := range strings.Split(rel, string(os.PathSeparator)) {
		if seg == "original" || seg == "osv" {
			return true
		}
	}
	return false
}

func isChecksumSidecar(name string) bool {
	for _, ext := range []string{".sha256", ".sha512", ".sha1", ".md5"} {
		if strings.HasSuffix(name, ext) {
			return true
		}
	}
	return false
}
