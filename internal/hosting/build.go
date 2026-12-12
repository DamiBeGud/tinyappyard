package hosting

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime/multipart"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

const maxUpload = 64 << 20
const maxBuild = 128 << 20
const maxFile = 32 << 20
const maxWorker = 256 << 10
const maxEntries = 2500
const maxData = 64 << 20
const maxPortable = maxBuild + maxData + (4 << 20)

var workerPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,62}$`)

type buildWriter struct {
	root  string
	names map[string]bool
	bytes int64
}

func portablePath(name string) bool {
	if len(name) > 246 || name == "." || !fs.ValidPath(name) || strings.ContainsAny(name, "\\:\x00") {
		return false
	}
	for _, segment := range strings.Split(name, "/") {
		if strings.HasSuffix(segment, ".") || strings.HasSuffix(segment, " ") {
			return false
		}
		for _, r := range segment {
			if r < 32 || r == 127 {
				return false
			}
		}
	}
	return true
}

func buildEntry(name string) (string, error) {
	if len(name) > 240 || !portablePath(name) {
		return "", fmt.Errorf("Invalid build path %q.", name)
	}
	if strings.EqualFold(strings.SplitN(name, "/", 2)[0], "workers") {
		entry := strings.TrimPrefix(name, "workers/")
		if !strings.HasSuffix(entry, ".js") || !workerPattern.MatchString(strings.TrimSuffix(entry, ".js")) {
			return "", fmt.Errorf("Worker entries must use workers/<name>.js.")
		}
		return name, nil
	}
	if strings.EqualFold(strings.SplitN(name, "/", 2)[0], "_platform") {
		return "", errors.New("The _platform path is reserved.")
	}
	return path.Join("build", name), nil
}

func (b *buildWriter) write(name string, r io.Reader) error {
	if len(b.names) >= maxEntries {
		return errors.New("The build contains too many files.")
	}
	key := strings.ToLower(name)
	if b.names[key] {
		return fmt.Errorf("Duplicate build path %q.", name)
	}
	b.names[key] = true
	limit := int64(maxFile)
	if strings.HasPrefix(name, "workers/") {
		limit = maxWorker
	}
	if total := int64(maxBuild) - b.bytes; total < limit {
		limit = total
	}
	filePath := filepath.Join(b.root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(filePath), 0700); err != nil {
		return err
	}
	file, err := os.OpenFile(filePath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(file, io.LimitReader(r, limit+1))
	if err := errors.Join(copyErr, file.Close()); err != nil {
		return err
	}
	if n > limit {
		return fmt.Errorf("The build or file %q exceeds its size limit.", name)
	}
	b.bytes += n
	return nil
}

func (b *buildWriter) extract(files []*zip.File, portable bool) error {
	if len(files) > maxEntries+4 {
		return errors.New("Archive contains too many entries.")
	}
	names := make(map[string]bool, len(files))
	for _, f := range files {
		name := strings.TrimSuffix(f.Name, "/")
		if !portablePath(name) {
			return fmt.Errorf("Invalid archive path %q.", name)
		}
		key := strings.ToLower(name)
		if names[key] {
			return fmt.Errorf("Duplicate archive path %q.", name)
		}
		names[key] = true
		if f.FileInfo().IsDir() {
			continue
		}
		if !f.Mode().IsRegular() {
			return fmt.Errorf("Archive entry %q is not a regular file.", name)
		}
		var target string
		var err error
		if portable {
			switch {
			case name == "manifest.json", name == "data.json":
				continue
			case strings.HasPrefix(name, "build/"):
				target, err = buildEntry(strings.TrimPrefix(name, "build/"))
				if err == nil && target != name {
					err = errors.New("Worker source must be outside build/.")
				}
			case strings.HasPrefix(name, "workers/"):
				target, err = buildEntry(name)
			default:
				err = fmt.Errorf("Unexpected portable archive entry %q.", name)
			}
		} else {
			target, err = buildEntry(name)
		}
		if err != nil {
			return err
		}
		reader, err := f.Open()
		if err != nil {
			return err
		}
		if err := errors.Join(b.write(target, reader), reader.Close()); err != nil {
			return err
		}
	}
	return nil
}

func (b *buildWriter) addUploads(files []*multipart.FileHeader) error {
	if len(files) == 0 {
		return errors.New("Choose an HTML file, site files or a ZIP archive.")
	}
	if len(files) == 1 && strings.EqualFold(path.Ext(files[0].Filename), ".zip") {
		r, err := files[0].Open()
		if err != nil {
			return err
		}
		defer r.Close()
		archive, err := zip.NewReader(r, files[0].Size)
		if err != nil {
			return errors.New("The ZIP archive could not be opened.")
		}
		return b.extract(archive.File, false)
	}
	for _, file := range files {
		name := file.Filename
		if len(files) == 1 && strings.EqualFold(path.Ext(name), ".html") {
			name = "index.html"
		}
		target, err := buildEntry(name)
		if err != nil {
			return err
		}
		r, err := file.Open()
		if err != nil {
			return err
		}
		if err := errors.Join(b.write(target, r), r.Close()); err != nil {
			return err
		}
	}
	return nil
}

func (b *buildWriter) checksum() (string, error) {
	if !b.names["build/index.html"] {
		return "", errors.New("The build must have index.html at its root.")
	}
	if stat, err := os.Stat(filepath.Join(b.root, "build", "index.html")); err != nil || stat.Size() == 0 {
		return "", errors.New("The build must have a nonempty index.html at its root.")
	}
	sum := sha256.New()
	err := filepath.WalkDir(b.root, func(filename string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		relative, err := filepath.Rel(b.root, filename)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		fmt.Fprintf(sum, "%s\x00%d\x00", filepath.ToSlash(relative), info.Size())
		file, err := os.Open(filename)
		if err != nil {
			return err
		}
		_, err = io.Copy(sum, file)
		return errors.Join(err, file.Close())
	})
	return hex.EncodeToString(sum.Sum(nil)), err
}

func (s *Service) deploy(a App, files []*multipart.FileHeader) (App, error) {
	dir, err := os.MkdirTemp(s.stage, "build-")
	if err != nil {
		return App{}, err
	}
	defer os.RemoveAll(dir)
	build := buildWriter{root: dir, names: make(map[string]bool)}
	if err := build.addUploads(files); err != nil {
		return App{}, err
	}
	checksum, err := build.checksum()
	if err != nil {
		return App{}, err
	}
	return s.saveBuild(a, dir, build.bytes, checksum, nil)
}

func (s *Service) WorkerScript(appID, name string) ([]byte, error) {
	if !workerPattern.MatchString(name) {
		return nil, ErrNotFound
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, err := appRecord(s.app, appID)
	if err != nil {
		return nil, err
	}
	version := r.GetString("active_version")
	if !r.GetBool("enabled") || version == "" {
		return nil, ErrNotFound
	}
	script, err := os.ReadFile(filepath.Join(s.versionPath(appID, version), "workers", name+".js"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	return script, err
}
