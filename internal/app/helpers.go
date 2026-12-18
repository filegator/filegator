package app

import (
	"os"

	"github.com/filegator/filegator/internal/config"
)

// fileExists reports whether path names anything at all.
func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// readOnlyReason explains why the configuration cannot be persisted.
//
// The store's own error only says "read-only"; that sent operators looking for
// a read-only mount when the cause was a folder that could not be created.
func readOnlyReason(store *config.Store) string {
	if why := store.Why(); why != "" {
		return why
	}
	return config.ErrReadOnly.Error()
}
