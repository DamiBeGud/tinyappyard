package workers

import (
	"crypto/aes"
	"crypto/cipher"
	"database/sql"
	"encoding/base64"
	"errors"
	"os"
	"regexp"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/migrations"
)

const secretTable = "application_worker_secrets"
const maxSecretSize = 4096
const maxSecretCount = 100

var errSecretsDisabled = errors.New("Set TINYAPPYARD_WORKER_KEY to enable worker secrets.")

var secretName = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

func init() {
	migrations.Register(func(app core.App) error {
		model := core.NewBaseCollection(secretTable)
		model.Fields.Add(
			&core.TextField{Name: "app_id", Required: true, Max: 15},
			&core.TextField{Name: "secret_name", Required: true, Max: 64, Pattern: secretName.String()},
			&core.TextField{Name: "ciphertext", Required: true, Hidden: true, Max: 6000},
		)
		model.AddIndex("idx_yard_secret_scope", true, "app_id, secret_name", "")
		return app.Save(model)
	}, func(app core.App) error {
		model, err := app.FindCollectionByNameOrId(secretTable)
		if err != nil {
			return err
		}
		return app.Delete(model)
	}, "1780000002_worker_secrets.go")
}

func environmentCipher() (cipher.AEAD, error) {
	raw := os.Getenv("TINYAPPYARD_WORKER_KEY")
	if raw == "" {
		return nil, nil
	}
	key, err := base64.StdEncoding.DecodeString(raw)
	if err != nil || len(key) != 32 {
		return nil, errors.New("TINYAPPYARD_WORKER_KEY must be 32 bytes encoded in standard base64")
	}
	c, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(c)
}

func (s *Service) SecretWritesEnabled() bool {
	return s.cipher != nil
}

func (s *Service) SecretNames(appID string) ([]string, error) {
	var values []struct {
		Name string `db:"secret_name"`
	}
	if err := s.app.RecordQuery(secretTable).Select("secret_name").
		Where(dbx.HashExp{"app_id": appID}).OrderBy("secret_name").All(&values); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(values))
	for _, value := range values {
		names = append(names, value.Name)
	}
	return names, nil
}

func secretRecord(app core.App, appID, name string) (*core.Record, error) {
	var record core.Record
	err := app.RecordQuery(secretTable).Where(dbx.HashExp{
		"app_id": appID, "secret_name": name,
	}).Limit(1).One(&record)
	return &record, err
}

func associatedData(appID, name string) []byte {
	return []byte(appID + "\x00" + name)
}

func (s *Service) SetSecret(appID, name, value string) error {
	if s.cipher == nil {
		return errSecretsDisabled
	}
	if !secretName.MatchString(name) || len(value) == 0 || len(value) > maxSecretSize {
		return errors.New("Enter an uppercase secret name and a value up to 4 KiB.")
	}
	sealed := s.cipher.Seal(nil, nil, []byte(value), associatedData(appID, name))
	return s.app.RunInTransaction(func(tx core.App) error {
		app, err := tx.FindRecordById("yard_apps", appID)
		if err != nil || app.GetBool("deleted") {
			return errors.New("App not found.")
		}
		record, err := secretRecord(tx, appID, name)
		if errors.Is(err, sql.ErrNoRows) {
			var row struct {
				Count int `db:"total"`
			}
			err := tx.RecordQuery(secretTable).Select("COUNT(*) AS total").Where(dbx.HashExp{"app_id": appID}).One(&row)
			if err != nil {
				return err
			}
			if row.Count >= maxSecretCount {
				return errors.New("This app has reached its secret limit.")
			}
			collection, err := tx.FindCollectionByNameOrId(secretTable)
			if err != nil {
				return err
			}
			record = core.NewRecord(collection)
			record.Set("app_id", appID)
			record.Set("secret_name", name)
		} else if err != nil {
			return err
		}
		record.Set("ciphertext", base64.StdEncoding.EncodeToString(sealed))
		return tx.Save(record)
	})
}

func (s *Service) RemoveSecret(appID, name string) error {
	record, err := secretRecord(s.app, appID, name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.app.Delete(record)
}

func (s *Service) DeleteSecrets(tx core.App, appID string) error {
	var records []*core.Record
	if err := tx.RecordQuery(secretTable).Where(dbx.HashExp{"app_id": appID}).All(&records); err != nil {
		return err
	}
	for _, record := range records {
		if err := tx.Delete(record); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) readSecret(app core.App, appID, name string) (*string, error) {
	if !secretName.MatchString(name) {
		return nil, errors.New("invalid secret name")
	}
	record, err := secretRecord(app, appID, name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil || s.cipher == nil {
		return nil, errors.New("secret unavailable")
	}
	data, err := base64.StdEncoding.DecodeString(record.GetString("ciphertext"))
	if err != nil {
		return nil, errors.New("secret unavailable")
	}
	plain, err := s.cipher.Open(nil, nil, data, associatedData(appID, name))
	if err != nil {
		return nil, errors.New("secret unavailable")
	}
	value := string(plain)
	return &value, nil
}
