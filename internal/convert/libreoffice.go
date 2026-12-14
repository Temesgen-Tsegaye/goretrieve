// Package convert provides an optional LibreOffice-based converter for legacy
// binary Office formats that the native parsers cannot read.
package convert

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// DefaultTimeout bounds one LibreOffice conversion.
const DefaultTimeout = 2 * time.Minute

// LibreOffice converts legacy Office documents to OOXML using a local
// soffice/libreoffice binary.
type LibreOffice struct {
	path    string
	timeout time.Duration
}

// New resolves the LibreOffice binary. An empty path searches PATH for
// "soffice" and then "libreoffice". A zero timeout uses DefaultTimeout.
func New(path string, timeout time.Duration) (*LibreOffice, error) {
	bin, err := resolveBinary(path)
	if err != nil {
		return nil, err
	}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	return &LibreOffice{path: bin, timeout: timeout}, nil
}

func resolveBinary(path string) (string, error) {
	if path == "" {
		for _, name := range []string{"soffice", "libreoffice"} {
			if p, err := exec.LookPath(name); err == nil {
				return p, nil
			}
		}
		return "", errors.New("libreoffice: neither soffice nor libreoffice found in PATH")
	}
	if strings.ContainsRune(path, os.PathSeparator) {
		st, err := os.Stat(path)
		if err != nil {
			return "", err
		}
		if st.Mode()&0o111 == 0 {
			return "", fmt.Errorf("libreoffice: %s is not executable", path)
		}
		return path, nil
	}
	p, err := exec.LookPath(path)
	if err != nil {
		return "", fmt.Errorf("libreoffice: %w", err)
	}
	return p, nil
}

// Available reports whether the configured binary is usable.
func (l *LibreOffice) Available() error {
	_, err := resolveBinary(l.path)
	return err
}

// IsLegacyExt reports whether ext is a legacy Office format we can convert.
func IsLegacyExt(ext string) bool {
	switch normalize(ext) {
	case "doc", "ppt", "xls", "rtf":
		return true
	}
	return false
}

// TargetExt returns the modern format LibreOffice converts ext to.
func TargetExt(ext string) (string, bool) {
	switch normalize(ext) {
	case "doc", "rtf":
		return "docx", true
	case "ppt":
		return "pptx", true
	case "xls":
		return "xlsx", true
	}
	return "", false
}

func normalize(ext string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(ext), "."))
}

// Convert runs a headless LibreOffice conversion. On success it returns the
// converted path and a cleanup function that removes the conversion directory.
// The caller must call cleanup even if it only needs the file briefly.
func (l *LibreOffice) Convert(ctx context.Context, src string) (string, func(), error) {
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(src)), ".")
	target, ok := TargetExt(ext)
	if !ok {
		return "", nil, fmt.Errorf("libreoffice: cannot convert .%s", ext)
	}

	dir, err := os.MkdirTemp("", "goretrieve-lo-*")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { os.RemoveAll(dir) }

	profile := filepath.Join(dir, "profile")
	if err := os.MkdirAll(profile, 0o755); err != nil {
		cleanup()
		return "", nil, err
	}
	profileURL := (&url.URL{Scheme: "file", Path: filepath.ToSlash(profile)}).String()

	cctx := ctx
	if l.timeout > 0 {
		var cancel context.CancelFunc
		cctx, cancel = context.WithTimeout(ctx, l.timeout)
		defer cancel()
	}

	args := []string{
		"--headless",
		"--nologo",
		"--norestore",
		"--nodefault",
		"--nofirststartwizard",
		"--invisible",
		"-env:UserInstallation=" + profileURL,
		"--convert-to", target,
		"--outdir", dir,
		src,
	}
	cmd := exec.CommandContext(cctx, l.path, args...)
	cmd.WaitDelay = 5 * time.Second
	output, err := cmd.CombinedOutput()
	if err != nil {
		cleanup()
		if cctx.Err() != nil {
			return "", nil, fmt.Errorf("libreoffice: conversion timed out: %w", cctx.Err())
		}
		return "", nil, fmt.Errorf("libreoffice: conversion failed: %w: %s", err, truncateOutput(output))
	}

	stem := strings.TrimSuffix(filepath.Base(src), filepath.Ext(src))
	out := filepath.Join(dir, stem+"."+target)
	if _, err := os.Stat(out); err != nil {
		// LibreOffice occasionally sanitises the output name. If exactly one
		// file with the target extension exists, use it.
		if alt, ok := singleOutput(dir, target); ok {
			out = alt
		} else {
			cleanup()
			return "", nil, fmt.Errorf("libreoffice: output %q not created", out)
		}
	}
	return out, cleanup, nil
}

func singleOutput(dir, ext string) (string, bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", false
	}
	var found string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if strings.EqualFold(filepath.Ext(e.Name()), "."+ext) {
			if found != "" {
				return "", false
			}
			found = filepath.Join(dir, e.Name())
		}
	}
	return found, found != ""
}

func truncateOutput(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 2048 {
		s = s[:2048] + "..."
	}
	return s
}
