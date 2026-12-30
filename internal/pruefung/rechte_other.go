//go:build !unix

package pruefung

import (
	"errors"

	"github.com/officialtaxz2/hostdeck/internal/aktualisieren"
)

// Den Dienst gibt es nur unter Linux.

func scanLocked(string, []aktualisieren.TrackedFile) ([]locked, int, error) { return nil, 0, nil }

func setModes(string, []locked, bool) ([]locked, error) {
	return nil, errors.New("geht nur unter Linux")
}
