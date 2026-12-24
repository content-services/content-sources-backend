package backfill

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
)

const statusDelivered = "delivered"

// stateRecord is the last outcome of one release. Only a delivered record makes a later run skip the release.
type stateRecord struct {
	Status      string     `json:"status"`
	DeliveredAt *time.Time `json:"delivered_at,omitempty"`
	Keys        []string   `json:"keys,omitempty"`
	Error       string     `json:"error,omitempty"`
	LastAttempt time.Time  `json:"last_attempt"`
}

// stateData is the JSON document. The header is informational except for partner and repository.
type stateData struct {
	Partner     string                  `json:"partner"`
	Repository  string                  `json:"repository"`
	Dir         string                  `json:"dir,omitempty"`
	Corrections string                  `json:"corrections,omitempty"`
	Releases    map[string]*stateRecord `json:"releases"`
}

// stateStore keeps the resume state of one partner and repository. A nil store
// is valid: it has no done releases and every write is a no-op.
type stateStore struct {
	path  string
	data  stateData
	dirty bool
}

// defaultStateFile names the state file after the partner and the repository.
func defaultStateFile(partner, repository string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	name := partner + "_" + strings.ReplaceAll(repository, "/", "-") + ".json"
	return filepath.Join(home, ".cache", "content-sources-backfill", name), nil
}

// openState reads the state file, or starts a new one when the file does not exist.
// It writes the file before returning so an unwritable path fails at startup.
func openState(in Input) (*stateStore, error) {
	st := &stateStore{path: in.StateFile}
	raw, err := os.ReadFile(in.StateFile)
	switch {
	case err == nil:
		if err := json.Unmarshal(raw, &st.data); err != nil {
			return nil, fmt.Errorf("state file %s is corrupt: %w", in.StateFile, err)
		}
	case errors.Is(err, os.ErrNotExist):
	default:
		return nil, fmt.Errorf("read state file %s: %w", in.StateFile, err)
	}
	if st.data.Partner != "" && (st.data.Partner != in.Partner || st.data.Repository != in.Repository) {
		return nil, fmt.Errorf("state file %s belongs to %s %s, not %s %s",
			in.StateFile, st.data.Partner, st.data.Repository, in.Partner, in.Repository)
	}
	if st.data.Releases == nil {
		st.data.Releases = map[string]*stateRecord{}
	}
	dir, corrections := absPath(in.Dir), absPath(in.Corrections)
	if len(st.data.Releases) > 0 && (st.data.Dir != dir || st.data.Corrections != corrections) {
		log.Warn().
			Str("state_file", in.StateFile).
			Str("state_dir", st.data.Dir).
			Str("state_corrections", st.data.Corrections).
			Str("dir", dir).
			Str("corrections", corrections).
			Msg("--dir or --corrections differ from the run that wrote the state file")
	}
	st.data.Partner = in.Partner
	st.data.Repository = in.Repository
	st.data.Dir = dir
	st.data.Corrections = corrections
	if err := st.save(); err != nil {
		return nil, err
	}
	return st, nil
}

func absPath(p string) string {
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

// delivered reports whether an earlier run delivered the release.
func (s *stateStore) delivered(purl string) bool {
	if s == nil {
		return false
	}
	rec, ok := s.data.Releases[purl]
	return ok && rec.Status == statusDelivered
}

// record stores the outcome of one release. With persist it writes the file now.
// Without persist the write waits for flush.
func (s *stateStore) record(purl string, rec stateRecord, persist bool) error {
	if s == nil {
		return nil
	}
	s.data.Releases[purl] = &rec
	s.dirty = true
	if persist {
		return s.save()
	}
	return nil
}

// flush writes any record that is not on disk yet.
func (s *stateStore) flush() error {
	if s == nil || !s.dirty {
		return nil
	}
	return s.save()
}

// save writes a temporary file in the same directory and renames it over the state file.
func (s *stateStore) save() error {
	raw, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return fmt.Errorf("encode state file: %w", err)
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create state directory %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(s.path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("write state file %s: %w", s.path, err)
	}
	_, werr := tmp.Write(raw)
	cerr := tmp.Close()
	if err := errors.Join(werr, cerr); err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("write state file %s: %w", s.path, err)
	}
	if err := os.Rename(tmp.Name(), s.path); err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("write state file %s: %w", s.path, err)
	}
	s.dirty = false
	return nil
}
