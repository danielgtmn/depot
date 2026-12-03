//go:build live

package azblob

// Live tests against Azure Blob Storage. They write below a random prefix
// and delete it afterwards, but they do cost requests. The container must
// exist. Run with:
//
//	DEPOT_LIVE_AZURE_ACCOUNT=… DEPOT_LIVE_AZURE_CONTAINER=… \
//	DEPOT_LIVE_AZURE_KEY=… \
//	go test -tags live -run Live -v ./azblob/
//
// DEPOT_LIVE_AZURE_SAS instead of _KEY to use a SAS token (a container SAS
// with the permissions rcwdl; the presign test then skips),
// DEPOT_LIVE_AZURE_ENDPOINT for another cloud, DEPOT_LIVE_AZURE_PREFIX to
// stay below a prefix.

import (
	"os"
	"testing"

	"github.com/ownlabs-dev/depot"
	"github.com/ownlabs-dev/depot/storetest"
)

func liveConfig(t *testing.T) Config {
	t.Helper()
	cfg := Config{
		Account:   os.Getenv("DEPOT_LIVE_AZURE_ACCOUNT"),
		Endpoint:  os.Getenv("DEPOT_LIVE_AZURE_ENDPOINT"),
		Container: os.Getenv("DEPOT_LIVE_AZURE_CONTAINER"),
		SharedKey: os.Getenv("DEPOT_LIVE_AZURE_KEY"),
		SASToken:  os.Getenv("DEPOT_LIVE_AZURE_SAS"),
		Prefix:    os.Getenv("DEPOT_LIVE_AZURE_PREFIX"),
	}
	if cfg.Account == "" || cfg.Container == "" || cfg.SharedKey == "" && cfg.SASToken == "" {
		t.Skip("set DEPOT_LIVE_AZURE_ACCOUNT, _CONTAINER and _KEY (or _SAS)")
	}
	t.Logf("live test against %v", cfg) // redacted
	return cfg
}

// liveStore is newTestStore without creating the container: the live
// tests never create containers.
func liveStore(t *testing.T, cfg Config) *Store {
	t.Helper()
	return newTestStoreWith(t, cfg, false)
}

func TestLiveConformance(t *testing.T) {
	cfg := liveConfig(t)
	storetest.Run(t, func(t *testing.T) depot.Store { return liveStore(t, cfg) })
}

func TestLivePresign(t *testing.T) {
	cfg := liveConfig(t)
	if cfg.SharedKey == "" {
		t.Skip("presigning needs DEPOT_LIVE_AZURE_KEY")
	}
	testPresign(t, liveStore(t, cfg))
}
