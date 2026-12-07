//go:build unix

package befehl

import (
	"errors"
	"io/fs"
	"os"
	"syscall"
)

// checkOwner: Die Datei gehört dem, unter dem HostDeck läuft (auf dem
// Server root). Eine Datei eines anderen Benutzers könnte der ändern.
func checkOwner(fi fs.FileInfo) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	if int(st.Uid) != os.Geteuid() {
		return errors.New("gehört nicht root; HostDeck führt den Befehl so nicht aus")
	}
	return nil
}
