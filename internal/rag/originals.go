package rag

import (
	"io"
	"os"
	"path/filepath"
	"strings"
)

// preserveOriginal stores the uploaded file under the project's originals
// directory and returns the persistent path. Re-uploading the same filename
// atomically replaces the previous copy; identical uploads keep the same path.
func (e *Engine) preserveOriginal(projectID, srcPath, displayName string) (string, error) {
	name := sanitizeFilename(displayName)
	if strings.TrimSpace(name) == "" || name == "." || name == ".." {
		name = "upload.bin"
	}
	dir := filepath.Join(e.originalDir, projectID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	dst := filepath.Join(dir, name)

	srcAbs, srcErr := filepath.Abs(srcPath)
	dstAbs, dstErr := filepath.Abs(dst)
	if srcErr == nil && dstErr == nil && srcAbs == dstAbs {
		return dst, nil
	}

	in, err := os.Open(srcPath)
	if err != nil {
		return "", err
	}
	defer in.Close()

	tmp, err := os.CreateTemp(dir, ".original-*")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := io.Copy(tmp, in); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		return "", err
	}
	cleanup = false
	return dst, nil
}

// PreserveOriginalPath returns the path where an upload named displayName was
// persisted for projectID.
func (e *Engine) PreserveOriginalPath(projectID, displayName string) string {
	if e == nil || e.originalDir == "" {
		return ""
	}
	return filepath.Join(e.originalDir, NormalizeProjectID(projectID), sanitizeFilename(displayName))
}
