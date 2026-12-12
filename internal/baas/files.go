package baas

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/filesystem"
)

var (
	badFile     = apiError{400, "invalid_file", "Expected one non-empty multipart file named file"}
	badFilename = apiError{400, "invalid_filename", "Invalid filename"}
)

func (s *Service) files(w http.ResponseWriter, r *http.Request, appID string, parts []string) error {
	if len(parts) == 0 {
		switch r.Method {
		case http.MethodGet:
			return listRecords(w, r, scoped(s.app, fileTable, appID).OrderBy("created", "resource_id"), fileMetadata)
		case http.MethodPost:
			return s.upload(w, r, appID)
		default:
			return allowed(w, "GET, POST")
		}
	}
	if !validID(parts[0]) {
		return badPath
	}
	fields := dbx.HashExp{"resource_id": parts[0]}
	switch r.Method {
	case http.MethodGet:
		return s.download(w, r, appID, fields)
	case http.MethodDelete:
		return s.remove(w, fileTable, appID, fields)
	default:
		return allowed(w, "GET, DELETE")
	}
}

func validFilename(name string) bool {
	return name != "" && name != "." && name != ".." && utf8.ValidString(name) &&
		len(name) <= 255 && !strings.ContainsAny(name, "/\\") &&
		strings.TrimSpace(name) == name && strings.IndexFunc(name, unicode.IsControl) == -1
}

func (s *Service) upload(w http.ResponseWriter, r *http.Request, appID string) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxFile+(64<<10))
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		var sizeErr *http.MaxBytesError
		if errors.As(err, &sizeErr) {
			return tooLarge
		}
		return badFile
	}
	defer r.MultipartForm.RemoveAll()
	uploads := r.MultipartForm.File["file"]
	if len(uploads) != 1 || len(r.MultipartForm.File) != 1 || uploads[0].Size == 0 {
		return badFile
	}
	if uploads[0].Size > maxFile {
		return tooLarge
	}
	fh := uploads[0]
	if !validFilename(fh.Filename) {
		return badFilename
	}
	file, err := filesystem.NewFileFromMultipart(fh)
	if err != nil {
		return err
	}
	stream, err := file.Reader.Open()
	if err != nil {
		return err
	}
	var prefix [512]byte
	n, readErr := io.ReadFull(stream, prefix[:])
	stream.Close()
	if readErr != nil && !errors.Is(readErr, io.ErrUnexpectedEOF) {
		return readErr
	}
	contentType := http.DetectContentType(prefix[:n])
	var record *core.Record
	if err := s.mutate(appID, func(tx core.App) error {
		record, err = createRecord(tx, fileTable, appID)
		if err != nil {
			return err
		}
		if err := s.saveFile(tx, record, file, contentType); err != nil {
			return err
		}
		return checkQuota(tx, appID)
	}); err != nil {
		return err
	}
	return writeJSON(w, http.StatusCreated, fileMetadata(record))
}

func storagePath(record *core.Record) string {
	return record.BaseFilesPath() + "/" + record.GetString("file")
}

func (s *Service) saveFile(tx core.App, record *core.Record, file *filesystem.File, contentType string) error {
	record.Set("file", file)
	record.Set("original_name", file.OriginalName)
	record.Set("size", file.Size)
	record.Set("content_type", contentType)
	if err := tx.Save(record); err != nil {
		return err
	}
	// PocketBase persists the object before committing the record. Remove the
	// new object if a later record or quota check rolls back the transaction.
	path := storagePath(record)
	tx.TxInfo().OnComplete(func(txErr error) error {
		if txErr == nil {
			return nil
		}
		fsys, err := s.app.NewFilesystem()
		if err != nil {
			return err
		}
		defer fsys.Close()
		err = fsys.Delete(path)
		if errors.Is(err, filesystem.ErrNotFound) {
			return nil
		}
		return err
	})
	return nil
}

func (s *Service) download(w http.ResponseWriter, r *http.Request, appID string, fields dbx.HashExp) error {
	record, err := find(s.app, fileTable, appID, fields)
	if err != nil {
		return err
	}
	fsys, err := s.app.NewFilesystem()
	if err != nil {
		return err
	}
	defer fsys.Close()
	fsys.SetContext(r.Context())
	reader, err := fsys.GetReader(storagePath(record))
	if err != nil {
		return err
	}
	defer reader.Close()

	file := fileMetadata(record)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": file.Name}))
	w.Header().Set("Content-Length", strconv.FormatInt(file.Size, 10))
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, reader); err != nil {
		s.app.Logger().Warn("App file download interrupted", "app", appID, "file", file.ID, "error", err)
	}
	return nil
}
