package hosting

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

type manifest struct {
	Format int `json:"format"`
	App    App `json:"app"`
}

func (s *Service) importApp(r io.ReaderAt, size int64, slug string) (App, error) {
	archive, err := zip.NewReader(r, size)
	if err != nil {
		return App{}, errors.New("The portable ZIP could not be opened.")
	}
	dir, err := os.MkdirTemp(s.stage, "import-")
	if err != nil {
		return App{}, err
	}
	defer os.RemoveAll(dir)
	build := buildWriter{root: dir, names: make(map[string]bool)}
	if err := build.extract(archive.File, true); err != nil {
		return App{}, err
	}
	var spec manifest
	var data json.RawMessage
	for _, entry := range archive.File {
		switch entry.Name {
		case "manifest.json":
			content, err := readEntry(entry, 8<<10)
			if err != nil {
				return App{}, err
			}
			if err := json.Unmarshal(content, &spec); err != nil {
				return App{}, errors.New("The portable ZIP has an invalid manifest.")
			}
		case "data.json":
			data, err = readEntry(entry, maxData)
			if err != nil {
				return App{}, err
			}
		}
	}
	if spec.Format != 1 {
		return App{}, errors.New("The portable ZIP format is unsupported.")
	}
	if slug != "" {
		spec.App.Slug = slug
	}
	if err := validateMetadata(spec.App); err != nil {
		return App{}, err
	}
	checksum, err := build.checksum()
	if err != nil {
		return App{}, err
	}
	return s.saveBuild(spec.App, dir, build.bytes, checksum, data)
}

func readEntry(entry *zip.File, max int64) ([]byte, error) {
	if !entry.Mode().IsRegular() || entry.UncompressedSize64 > uint64(max) {
		return nil, fmt.Errorf("Portable entry %q exceeds its size limit or is not a regular file.", entry.Name)
	}
	r, err := entry.Open()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	content, err := io.ReadAll(io.LimitReader(r, max+1))
	if int64(len(content)) > max {
		return nil, fmt.Errorf("Portable entry %q exceeds its size limit.", entry.Name)
	}
	return content, err
}

func (s *Service) exportApp(appID string, out io.Writer) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, err := appRecord(s.app, appID)
	if err != nil {
		return "", err
	}
	a := fromRecord(r)
	root := s.versionPath(a.ID, a.ActiveVersion)
	if a.ActiveVersion == "" {
		return "", ErrNotFound
	}
	writer := zip.NewWriter(out)
	writeJSON := func(name string, data []byte) error {
		entry, err := writer.Create(name)
		if err != nil {
			return err
		}
		_, err = entry.Write(data)
		return err
	}
	content, err := json.Marshal(manifest{Format: 1, App: a})
	if err == nil {
		err = writeJSON("manifest.json", content)
	}
	if err == nil && s.exportData != nil {
		var data json.RawMessage
		data, err = s.exportData(appID)
		if err == nil && len(data) > maxData {
			err = errors.New("App data exceeds the portable export limit.")
		}
		if err == nil && len(data) > 0 {
			err = writeJSON("data.json", data)
		}
	}
	if err == nil {
		err = filepath.WalkDir(root, func(name string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				return errors.New("Build contains an unexpected file type.")
			}
			relative, err := filepath.Rel(root, name)
			if err != nil {
				return err
			}
			entry, err := writer.Create(filepath.ToSlash(relative))
			if err != nil {
				return err
			}
			file, err := os.Open(name)
			if err != nil {
				return err
			}
			_, err = io.Copy(entry, file)
			return errors.Join(err, file.Close())
		})
	}
	return a.Slug, errors.Join(err, writer.Close())
}
