//go:build live

package s3

// Live tests against a real provider (AWS, Hetzner, B2, …). They write
// below a random prefix and delete it afterwards, but they do cost
// requests. Run with:
//
//	DEPOT_LIVE_S3_ENDPOINT=https://fsn1.your-objectstorage.com \
//	DEPOT_LIVE_S3_REGION=fsn1 DEPOT_LIVE_S3_BUCKET=… \
//	DEPOT_LIVE_S3_ACCESS_KEY=… DEPOT_LIVE_S3_SECRET_KEY=… \
//	go test -tags live -run Live -v ./s3/
//
// DEPOT_LIVE_S3_PATH_STYLE=true for path-style URLs, DEPOT_LIVE_S3_PREFIX
// to stay below a prefix the credentials are limited to.

import (
	"os"
	"testing"

	"github.com/ownlabs-dev/depot"
	"github.com/ownlabs-dev/depot/storetest"
)

func liveConfig(t *testing.T) Config {
	t.Helper()
	cfg := Config{
		Endpoint:        os.Getenv("DEPOT_LIVE_S3_ENDPOINT"),
		Region:          os.Getenv("DEPOT_LIVE_S3_REGION"),
		Bucket:          os.Getenv("DEPOT_LIVE_S3_BUCKET"),
		AccessKeyID:     os.Getenv("DEPOT_LIVE_S3_ACCESS_KEY"),
		SecretAccessKey: os.Getenv("DEPOT_LIVE_S3_SECRET_KEY"),
		SessionToken:    os.Getenv("DEPOT_LIVE_S3_SESSION_TOKEN"),
		PathStyle:       os.Getenv("DEPOT_LIVE_S3_PATH_STYLE") == "true",
		Prefix:          os.Getenv("DEPOT_LIVE_S3_PREFIX"),
	}
	if cfg.Region == "" || cfg.Bucket == "" || cfg.AccessKeyID == "" {
		t.Skip("set DEPOT_LIVE_S3_REGION, _BUCKET, _ACCESS_KEY and _SECRET_KEY (and _ENDPOINT unless AWS)")
	}
	t.Logf("live test against %v", cfg) // redacted
	return cfg
}

// The bucket must exist; the live tests never create buckets.
func TestLiveConformance(t *testing.T) {
	cfg := liveConfig(t)
	storetest.Run(t, func(t *testing.T) depot.Store { return newTestStoreNoBucket(t, cfg) })
}
