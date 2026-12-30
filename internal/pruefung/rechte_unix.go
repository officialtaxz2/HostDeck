//go:build unix

package pruefung

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"syscall"

	"github.com/officialtaxz2/hostdeck/internal/aktualisieren"
)

// scanLocked: siehe lockedFiles. Es folgt keinen Verknüpfungen und verlässt
// den Git-Ordner nicht (os.Root).
func scanLocked(top string, files []aktualisieren.TrackedFile) (out []locked, secrets int, err error) {
	root, err := os.OpenRoot(top)
	if err != nil {
		return nil, 0, err
	}
	defer root.Close()
	if fi, err := root.Lstat(".git/config"); err != nil || fi.Mode().Perm()&0o044 != 0o044 {
		return nil, 0, nil
	}
	fi, err := root.Stat(".")
	if err != nil {
		return nil, 0, err
	}
	owner := uidOf(fi)
	add := func(p string, dir bool) {
		fi, err := root.Lstat(p)
		if err != nil || fi.Mode().Perm()&0o077 != 0 || fi.IsDir() != dir || (!dir && !fi.Mode().IsRegular()) {
			return
		}
		if u := uidOf(fi); u != 0 && u != owner {
			return
		}
		if secretName.MatchString(p) {
			secrets++
			return
		}
		old := uint32(fi.Mode().Perm())
		add := uint32(0o044)
		if dir || old&0o100 != 0 {
			add = 0o055
		}
		out = append(out, locked{Path: p, Old: old, New: old | add})
	}
	for _, d := range trackedDirs(files) {
		add(d, true)
	}
	for _, f := range files {
		add(f.Path, false)
	}
	return out, secrets, nil
}

func uidOf(fi fs.FileInfo) uint32 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return st.Uid
	}
	return ^uint32(0)
}

// setModes setzt die Rechte. Es öffnet jede Datei ohne Verknüpfungen und nur
// im Git-Ordner und ändert sie über den Deskriptor, und nur, wenn sie noch
// die Rechte von vorher hat: So kann niemand mit Zugriff auf den Ordner
// HostDeck eine andere Datei unterschieben. back dreht vorher und nachher um.
func setModes(top string, list []locked, back bool) (done []locked, err error) {
	root, err := os.OpenRoot(top)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	owner := uint32(0)
	if fi, err := root.Stat("."); err == nil {
		owner = uidOf(fi)
	}
	var errs []error
	for _, l := range list {
		from, to := l.Old, l.New
		if back {
			from, to = to, from
		}
		if err := setMode(root, l.Path, from, to, owner); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", l.Path, err))
			continue
		}
		done = append(done, l)
	}
	return done, errors.Join(errs...)
}

var errOther = errors.New("hat sich inzwischen geändert")

func setMode(root *os.Root, p string, from, to, owner uint32) error {
	// Der Ordner der Datei wird Teil für Teil geöffnet: O_NOFOLLOW gilt nur
	// für den letzten Teil.
	for d := path.Dir(p); d != "." && d != "/"; d = path.Dir(d) {
		if fi, err := root.Lstat(d); err != nil || !fi.IsDir() {
			return errOther
		}
	}
	f, err := root.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || uint32(fi.Mode().Perm()) != from || (!fi.IsDir() && (!fi.Mode().IsRegular() || st.Nlink != 1)) || (st.Uid != 0 && st.Uid != owner) {
		return errOther
	}
	return f.Chmod(fi.Mode()&^0o777 | fs.FileMode(to))
}
