package ingest

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

type expandError struct {
	path string
	err  error
}

// expandInputs turns files and directories into a de-duplicated file list.
// Directory walks are lexical and skip skipDir so generated output is never
// ingested as input.
func expandInputs(inputs []string, recursive bool, skipDir string) ([]fileEntry, []expandError) {
	var files []fileEntry
	var errs []expandError
	seen := map[string]bool{}

	add := func(path, abs string) {
		if abs == "" || seen[abs] {
			return
		}
		seen[abs] = true
		files = append(files, fileEntry{path: path, abs: abs})
	}

	addFile := func(path string) {
		abs, err := filepath.Abs(path)
		if err != nil {
			abs = filepath.Clean(path)
		}
		add(path, abs)
	}

	for _, input := range inputs {
		info, err := os.Stat(input)
		if err != nil {
			errs = append(errs, expandError{path: input, err: err})
			continue
		}
		if !info.IsDir() {
			if info.Mode().IsRegular() {
				addFile(input)
			}
			continue
		}

		root := input
		walkErr := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				errs = append(errs, expandError{path: path, err: err})
				if d != nil && d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				abs, aerr := filepath.Abs(path)
				if aerr == nil && skipDir != "" && withinDir(abs, skipDir) {
					return filepath.SkipDir
				}
				if !recursive && path != root {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() {
				return nil
			}
			addFile(path)
			return nil
		})
		if walkErr != nil {
			errs = append(errs, expandError{path: root, err: walkErr})
		}
	}
	return files, errs
}

func withinDir(path, dir string) bool {
	path = filepath.Clean(path)
	dir = filepath.Clean(dir)
	if path == dir {
		return true
	}
	return strings.HasPrefix(path, dir+string(filepath.Separator))
}
