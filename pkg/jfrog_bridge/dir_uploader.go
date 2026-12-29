package jfrog_bridge

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// dirUploader writes partner object bytes under a local directory.
// It does not open the partner client.
type dirUploader struct {
	dir string
}

func newDirUploader(dir string) (*dirUploader, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("create output directory: %w", err)
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("output directory: %w", err)
	}
	return &dirUploader{dir: abs}, nil
}

func (d *dirUploader) UploadFile(_ context.Context, key string, data []byte, _ string) error {
	rel := strings.TrimPrefix(key, "/")
	if rel == "" || strings.HasSuffix(rel, ".asc") {
		return fmt.Errorf("refusing key %q", key)
	}
	full := filepath.Clean(filepath.Join(d.dir, filepath.FromSlash(rel)))
	if full != d.dir && !strings.HasPrefix(full, d.dir+string(os.PathSeparator)) {
		return fmt.Errorf("key %q escapes the output directory", key)
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
		return fmt.Errorf("create key directory: %w", err)
	}
	if err := os.WriteFile(full, data, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", key, err)
	}
	return nil
}

func (d *dirUploader) UploadRootFile(ctx context.Context, key string, data []byte, contentType string) error {
	return d.UploadFile(ctx, key, data, contentType)
}

func (d *dirUploader) VerifyDelivery(context.Context, string) error { return nil }

func (d *dirUploader) Ping(context.Context) error { return nil }
