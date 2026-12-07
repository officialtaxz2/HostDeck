//go:build !unix

package aktualisieren

import (
	"context"
	"errors"
	"io"
)

// RunCommand gibt es nur auf Linux.
func (Exec) RunCommand(context.Context, CommandSpec, io.Writer) (int, error) {
	return -1, errors.New("eigene Befehle laufen nur auf Linux")
}

func lookupAccount(string) (Account, error) { return Account{Name: "root"}, nil }
