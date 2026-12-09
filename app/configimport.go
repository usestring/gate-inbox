package app

import (
	"path/filepath"
	"time"

	"github.com/usestring/gate-inbox/internal/store"
)

// importConfig imports the config dir's config.toml into its store on the
// first start of a build that keeps config there, and does nothing after:
// see store.ImportConfigDir. The returned import is empty when there was
// nothing to import.
func importConfig(dir string) (store.ConfigImport, error) {
	st, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		return store.ConfigImport{}, err
	}
	defer st.Close()
	imported, _, err := st.ImportConfigDir(dir, time.Now())
	return imported, err
}
