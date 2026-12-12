package baas

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/filesystem"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
)

type exportedDocument struct {
	Collection string `json:"collection"`
	document
}

type exportedFile struct {
	fileItem
	Bytes []byte `json:"bytes,omitempty"`
}

type snapshot struct {
	KeyValues []kvItem           `json:"keyValues"`
	Documents []exportedDocument `json:"documents"`
	Files     []exportedFile     `json:"files"`
}

func (s *Service) Explore(appID string) (json.RawMessage, error) {
	return s.snapshot(appID, false)
}

func (s *Service) Export(appID string) (json.RawMessage, error) {
	return s.snapshot(appID, true)
}

func (s *Service) snapshot(appID string, includeFileBytes bool) (json.RawMessage, error) {
	result := snapshot{
		KeyValues: []kvItem{},
		Documents: []exportedDocument{},
		Files:     []exportedFile{},
	}
	err := s.app.RunInTransaction(func(tx core.App) error {
		var keys, documents, files []*core.Record
		if err := scoped(tx, kvTable, appID).OrderBy("key").All(&keys); err != nil {
			return err
		}
		if err := scoped(tx, docTable, appID).OrderBy("bucket", "resource_id").All(&documents); err != nil {
			return err
		}
		if err := scoped(tx, fileTable, appID).OrderBy("resource_id").All(&files); err != nil {
			return err
		}
		for _, record := range keys {
			result.KeyValues = append(result.KeyValues, keyValue(record))
		}
		for _, record := range documents {
			result.Documents = append(result.Documents, exportedDocument{Collection: record.GetString("bucket"), document: doc(record)})
		}
		var fsys *filesystem.System
		if includeFileBytes && len(files) > 0 {
			var err error
			fsys, err = tx.NewFilesystem()
			if err != nil {
				return err
			}
			defer fsys.Close()
		}
		for _, record := range files {
			file := exportedFile{fileItem: fileMetadata(record)}
			if fsys != nil {
				data, err := readSnapshotFile(fsys, storagePath(record), file.Size)
				if err != nil {
					return fmt.Errorf("read app file %s: %w", file.ID, err)
				}
				file.Bytes = data
			}
			result.Files = append(result.Files, file)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(result); err != nil {
		return nil, err
	}
	if buffer.Len() > maxTransfer {
		return nil, errors.New("app data exceeds the portable export size limit")
	}
	return bytes.TrimSpace(buffer.Bytes()), nil
}

func readSnapshotFile(fsys *filesystem.System, path string, size int64) ([]byte, error) {
	if size <= 0 || size > maxFile {
		return nil, badFile
	}
	reader, err := fsys.GetReader(path)
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, size+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != size {
		return nil, errors.New("stored file size differs from the metadata")
	}
	return data, nil
}

// Import restores a snapshot as part of the caller's app creation transaction.
func (s *Service) Import(tx core.App, appID string, data json.RawMessage) error {
	if tx.TxInfo() == nil {
		return errors.New("app data import requires a transaction")
	}
	if len(data) == 0 || bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil
	}
	if len(data) > maxTransfer {
		return tooLarge
	}
	var incoming snapshot
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&incoming); err != nil {
		return fmt.Errorf("invalid app data snapshot: %w", err)
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return errors.New("invalid data after app snapshot")
	}
	if len(incoming.KeyValues)+len(incoming.Documents)+len(incoming.Files) > 10000 {
		return errQuota
	}
	for _, entry := range incoming.KeyValues {
		if !validName(entry.Key) || !json.Valid(entry.Value) || len(entry.Value) > maxJSON {
			return errors.New("invalid key-value record in app snapshot")
		}
		record, err := createRecord(tx, kvTable, appID)
		if err != nil {
			return err
		}
		setKeyValue(record, entry.Key, entry.Value)
		if err := tx.Save(record); err != nil {
			return err
		}
	}
	for _, entry := range incoming.Documents {
		if !validName(entry.Collection) || !validID(entry.ID) || len(entry.Data) > maxJSON {
			return errors.New("invalid document in app snapshot")
		}
		if _, err := object(entry.Data); err != nil {
			return err
		}
		record, err := createRecord(tx, docTable, appID)
		if err != nil {
			return err
		}
		record.Set("resource_id", entry.ID)
		record.Set("bucket", entry.Collection)
		record.Set("data", entry.Data)
		if err := setDate(record, "created", entry.Created); err != nil {
			return err
		}
		if err := setDate(record, "updated", entry.Updated); err != nil {
			return err
		}
		if err := tx.Save(record); err != nil {
			return err
		}
	}
	for _, entry := range incoming.Files {
		if !validFilename(entry.Name) || !validID(entry.ID) || entry.Size != int64(len(entry.Bytes)) ||
			entry.Size < 1 || entry.Size > maxFile {
			return errors.New("invalid file in app snapshot")
		}
		record, err := createRecord(tx, fileTable, appID)
		if err != nil {
			return err
		}
		record.Set("resource_id", entry.ID)
		if err := setDate(record, "created", entry.Created); err != nil {
			return err
		}
		file, err := filesystem.NewFileFromBytes(entry.Bytes, entry.Name)
		if err != nil {
			return err
		}
		if err := s.saveFile(tx, record, file, http.DetectContentType(entry.Bytes)); err != nil {
			return err
		}
	}
	return checkQuota(tx, appID)
}

func setDate(record *core.Record, field, raw string) error {
	date, err := types.ParseDateTime(raw)
	if err != nil || date.IsZero() {
		return fmt.Errorf("invalid snapshot timestamp for %s", field)
	}
	record.SetRaw(field, date)
	return nil
}

// Delete removes application data in the caller's app deletion transaction.
func (s *Service) Delete(tx core.App, appID string) error {
	for _, table := range []string{kvTable, docTable, fileTable} {
		var records []*core.Record
		if err := scoped(tx, table, appID).All(&records); err != nil {
			return err
		}
		for _, record := range records {
			if err := tx.Delete(record); err != nil {
				return err
			}
		}
	}
	return nil
}
