package baas

import (
	"errors"
	"fmt"
	"os"
	"strconv"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// ConfigureStorage applies optional S3 settings for this process. Call it
// after PocketBase has bootstrapped and before serving requests.
func ConfigureStorage(app core.App) error {
	raw, configured := os.LookupEnv("TINYAPPYARD_S3_ENABLED")
	if !configured {
		return nil
	}
	enabled, err := strconv.ParseBool(raw)
	if err != nil {
		return errors.New("TINYAPPYARD_S3_ENABLED must be true or false")
	}
	if !enabled {
		app.Settings().S3.Enabled = false
		return nil
	}
	config := core.S3Config{
		Enabled:   true,
		Bucket:    os.Getenv("TINYAPPYARD_S3_BUCKET"),
		Region:    os.Getenv("TINYAPPYARD_S3_REGION"),
		Endpoint:  os.Getenv("TINYAPPYARD_S3_ENDPOINT"),
		AccessKey: os.Getenv("TINYAPPYARD_S3_ACCESS_KEY"),
		Secret:    os.Getenv("TINYAPPYARD_S3_SECRET"),
	}
	if raw, set := os.LookupEnv("TINYAPPYARD_S3_FORCE_PATH_STYLE"); set {
		config.ForcePathStyle, err = strconv.ParseBool(raw)
		if err != nil {
			return errors.New("TINYAPPYARD_S3_FORCE_PATH_STYLE must be true or false")
		}
	}
	if err := config.Validate(); err != nil {
		return fmt.Errorf("invalid S3 storage configuration: %w", err)
	}
	app.Settings().S3 = config
	return nil
}
