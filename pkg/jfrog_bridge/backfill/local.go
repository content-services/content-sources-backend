package backfill

import (
	"bytes"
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
		docs, err := loadActionFiles(dir, dirActionsFile, false)
		if err != nil {
			return localIndex{}, err
		}
		for purl, doc := range docs {
			idx.byPurl[purl] = doc
		}
	}
	if corrections != "" {
		docs, err := loadActionFiles(corrections, correctionsActionsFile, true)
		if err != nil {
			return localIndex{}, err
		}
		// A corrections record replaces the dir-drop record for that purl.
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
	Module      string          `json:"module"`
	Purl        string          `json:"purl"`
	Build       string          `json:"build"`
	SBOM        json.RawMessage `json:"sbom"`
	SBOMPath    string          `json:"sbom_path"`
	VEX         json.RawMessage `json:"vex"`
	VEXPath     string          `json:"vex_path"`
	SBOMReplace json.RawMessage `json:"sbom_replace"`
	VEXAdd      json.RawMessage `json:"vex_add"`
}

func loadActionFiles(root, filename string, corrections bool) (map[string]*localDoc, error) {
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
				if corrections {
					return fmt.Errorf("duplicate correction %s", purl)
				}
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
	if filepath.Base(path) == correctionsActionsFile {
		return readCorrections(root, path, builds)
	}
	return readDirDrop(root, path, builds)
}

func readDirDrop(root, path string, builds []actionBuild) (map[string]*localDoc, error) {
	out := map[string]*localDoc{}
	baseDir := filepath.Dir(path)
	for _, build := range builds {
		purl, doc, err := readDirBuild(root, baseDir, path, build)
		if err != nil {
			return nil, err
		}
		if _, ok := out[purl]; ok {
			continue
		}
		out[purl] = doc
	}
	return out, nil
}

func readDirBuild(root, baseDir, path string, build actionBuild) (string, *localDoc, error) {
	raw := build.Module
	if raw == "" {
		raw = build.Purl
	}
	if raw == "" {
		return "", nil, fmt.Errorf("%s has an entry with no module purl", path)
	}
	purl, _, _, _, err := mavenCoordinate(raw)
	if err != nil {
		return "", nil, err
	}
	sbomRel, err := fieldPath(build.SBOM, build.SBOMPath)
	if err != nil {
		return "", nil, fmt.Errorf("%s sbom: %w", path, err)
	}
	vexRel, err := fieldPath(build.VEX, build.VEXPath)
	if err != nil {
		return "", nil, fmt.Errorf("%s vex: %w", path, err)
	}
	doc := &localDoc{}
	if err := fillDoc(doc, root, baseDir, sbomRel, vexRel, false); err != nil {
		return "", nil, err
	}
	return purl, doc, nil
}

func readCorrections(root, path string, builds []actionBuild) (map[string]*localDoc, error) {
	out := map[string]*localDoc{}
	baseDir := filepath.Dir(path)
	for _, build := range builds {
		if !hasJSON(build.SBOMReplace) && !hasJSON(build.VEXAdd) {
			purl, doc, err := readDirBuild(root, baseDir, path, build)
			if err != nil {
				return nil, err
			}
			if err := putCorrection(out, purl, doc); err != nil {
				return nil, err
			}
			continue
		}
		pairs, err := correctionPairs(build)
		if err != nil {
			return nil, err
		}
		buildDir, err := correctionBuildDir(baseDir, build.Build)
		if err != nil {
			return nil, err
		}
		for _, pair := range pairs {
			sbomName := fileBase(pair.sbomPath)
			vexName := fileBase(pair.vexPath)
			if sbomName == "" || vexName == "" {
				return nil, fmt.Errorf("correction %s has no file name", pair.purl)
			}
			doc := &localDoc{}
			sbomRel := filepath.Join("corrected", "sbom", sbomName)
			vexRel := filepath.Join("corrected", "vex", vexName)
			if err := fillDoc(doc, root, buildDir, sbomRel, vexRel, true); err != nil {
				return nil, err
			}
			if doc.hasVEX {
				doc.vexName = fileBase(pair.vexPath)
			}
			if err := putCorrection(out, pair.purl, doc); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

type correctionPair struct {
	purl     string
	sbomPath string
	vexPath  string
}

type correctionVEX struct {
	Path   string `json:"path"`
	Module string `json:"module"`
}

type correctionSBOM struct {
	Path string `json:"path"`
}

func correctionPairs(build actionBuild) ([]correctionPair, error) {
	vexes, err := decodeActionList[correctionVEX](build.VEXAdd)
	if err != nil {
		return nil, fmt.Errorf("parse vex_add: %w", err)
	}
	sboms, err := decodeActionList[correctionSBOM](build.SBOMReplace)
	if err != nil {
		return nil, fmt.Errorf("parse sbom_replace: %w", err)
	}
	if len(vexes) == 0 || len(sboms) == 0 {
		return nil, fmt.Errorf("correction build %s needs an SBOM and a VEX", correctionLabel(build))
	}
	used := make([]bool, len(sboms))
	pairs := make([]correctionPair, 0, len(vexes))
	for _, vex := range vexes {
		module := vex.Module
		if module == "" {
			module = build.Module
		}
		if module == "" {
			module = build.Purl
		}
		purl, _, artifact, version, err := mavenCoordinate(module)
		if err != nil {
			return nil, err
		}
		want := artifact + "-" + version + ".bom.json"
		idx := -1
		for i, sbom := range sboms {
			if used[i] || filepath.Base(sbom.Path) != want {
				continue
			}
			if idx >= 0 {
				return nil, fmt.Errorf("correction %s has two SBOMs", purl)
			}
			idx = i
		}
		if idx < 0 {
			return nil, fmt.Errorf("correction %s has no SBOM", purl)
		}
		used[idx] = true
		pairs = append(pairs, correctionPair{purl: purl, sbomPath: sboms[idx].Path, vexPath: vex.Path})
	}
	for i, ok := range used {
		if !ok {
			return nil, fmt.Errorf("correction SBOM %s has no module", sboms[i].Path)
		}
	}
	return pairs, nil
}

func putCorrection(out map[string]*localDoc, purl string, doc *localDoc) error {
	if _, ok := out[purl]; ok {
		return fmt.Errorf("duplicate correction %s", purl)
	}
	out[purl] = doc
	return nil
}

func correctionBuildDir(actionDir, build string) (string, error) {
	if build == "" {
		return actionDir, nil
	}
	if strings.Contains(build, "..") || strings.ContainsAny(build, `/\`) {
		return "", fmt.Errorf("correction build %q is not a directory name", build)
	}
	return filepath.Join(actionDir, build), nil
}

func correctionLabel(build actionBuild) string {
	if build.Build != "" {
		return build.Build
	}
	if build.Module != "" {
		return build.Module
	}
	return build.Purl
}

func fillDoc(doc *localDoc, root, baseDir, sbomRel, vexRel string, missingOK bool) error {
	if sbomRel != "" {
		body, ok, err := readRel(root, baseDir, sbomRel, missingOK)
		if err != nil {
			return err
		}
		if ok {
			doc.sbom = body
			doc.hasSBOM = true
		}
	}
	if vexRel != "" {
		body, ok, err := readRel(root, baseDir, vexRel, missingOK)
		if err != nil {
			return err
		}
		if ok {
			doc.vex = body
			doc.hasVEX = true
			doc.vexName = fileBase(vexRel)
		}
	}
	return nil
}

func fileBase(rel string) string {
	base := filepath.Base(rel)
	if base == "." || base == ".." || strings.ContainsAny(base, `/\`) {
		return ""
	}
	return base
}

func fieldPath(raw json.RawMessage, alt string) (string, error) {
	if !hasJSON(raw) {
		return alt, nil
	}
	if bytes.TrimSpace(raw)[0] == '"' {
		var path string
		if err := json.Unmarshal(raw, &path); err != nil {
			return "", err
		}
		if path != "" {
			return path, nil
		}
		return alt, nil
	}
	var obj struct {
		File string `json:"file"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return "", err
	}
	if obj.File != "" {
		return obj.File, nil
	}
	return alt, nil
}

func hasJSON(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	return len(raw) > 0 && string(raw) != "null"
}

func decodeActionList[T any](raw json.RawMessage) ([]T, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil, fmt.Errorf("actions entry is empty")
	}
	if raw[0] == '[' {
		var items []T
		if err := json.Unmarshal(raw, &items); err != nil {
			return nil, err
		}
		return items, nil
	}
	var item T
	if err := json.Unmarshal(raw, &item); err != nil {
		return nil, err
	}
	return []T{item}, nil
}

// mavenCoordinate accepts a Maven package-url or group:artifact@version.
// It does not read base.now. The version in the coordinate is the version used.
func mavenCoordinate(raw string) (purl, group, artifact, version string, err error) {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "pkg:") {
		parsed, parseErr := packageurl.FromString(raw)
		if parseErr != nil || parsed.Type != "maven" || parsed.Namespace == "" || parsed.Name == "" || parsed.Version == "" {
			return "", "", "", "", fmt.Errorf("module %q is not a maven purl", raw)
		}
		group, artifact, version = parsed.Namespace, parsed.Name, parsed.Version
	} else {
		name, ver, ok := strings.Cut(raw, "@")
		grp, art, ok2 := strings.Cut(name, ":")
		if !ok || !ok2 || grp == "" || art == "" || ver == "" || strings.Contains(art, ":") {
			return "", "", "", "", fmt.Errorf("module %q is not a maven coordinate", raw)
		}
		group, artifact, version = grp, art, ver
	}
	purl = packageurl.NewPackageURL("maven", group, artifact, version, nil, "").ToString()
	return purl, group, artifact, version, nil
}

func readRel(root, baseDir, rel string, missingOK bool) ([]byte, bool, error) {
	if rel == "" || filepath.IsAbs(rel) {
		return nil, false, fmt.Errorf("path %q escapes the directory", rel)
	}
	if fileBase(rel) == "" {
		return nil, false, fmt.Errorf("path %q escapes the directory", rel)
	}
	full := filepath.Clean(filepath.Join(baseDir, rel))
	root = filepath.Clean(root)
	if full != root && !strings.HasPrefix(full, root+string(os.PathSeparator)) {
		return nil, false, fmt.Errorf("path %q escapes the directory", rel)
	}
	if ignoredPath(full) {
		return nil, false, nil
	}
	info, err := os.Lstat(full)
	if err != nil {
		if missingOK && os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("read %s: %w", rel, err)
	}
	if info.IsDir() {
		return nil, false, fmt.Errorf("read %s: is a directory", rel)
	}
	resolved, err := filepath.EvalSymlinks(full)
	if err != nil {
		return nil, false, fmt.Errorf("read %s: %w", rel, err)
	}
	rootResolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, false, fmt.Errorf("read %s: %w", rel, err)
	}
	inside, err := filepath.Rel(rootResolved, resolved)
	if err != nil || inside == ".." || strings.HasPrefix(inside, ".."+string(os.PathSeparator)) {
		return nil, false, fmt.Errorf("path %q escapes the directory", rel)
	}
	if ignoredPath(resolved) {
		return nil, false, nil
	}
	data, err := os.ReadFile(resolved) //nolint:gosec // G304: resolved is constrained to the operator directory
	if err != nil {
		return nil, false, fmt.Errorf("read %s: %w", rel, err)
	}
	return data, true, nil
}

func ignoredPath(full string) bool {
	base := filepath.Base(full)
	if strings.HasSuffix(strings.ToLower(base), ".asc") || isChecksumSidecar(base) {
		return true
	}
	for _, seg := range strings.Split(full, string(os.PathSeparator)) {
		if seg == "original" || seg == "osv" {
			return true
		}
	}
	return false
}

func isChecksumSidecar(name string) bool {
	lower := strings.ToLower(name)
	for _, ext := range []string{".sha256", ".sha512", ".sha1", ".md5"} {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}
