//go:build unix

package aktualisieren

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"syscall"
	"time"
)

// RunCommand führt einen eigenen Befehl aus: bash -c im Ordner, als eigene
// Prozessgruppe, ohne Eingabe und mit schmaler Umgebung. Beim Zeitlimit
// bekommt die ganze Gruppe SIGTERM, nach killDelay SIGKILL; ebenso, was
// nach dem Ende des Skripts in der Gruppe noch läuft. Die Ausgabe
// geht nur nach out, ohne Zwischenpuffer.
func (Exec) RunCommand(ctx context.Context, spec CommandSpec, out io.Writer) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, spec.Timeout)
	defer cancel()
	// Einmal lesen: Die Goroutinen unten laufen über das Ende hinaus.
	delay := killDelay
	// umask wie in einer üblichen Shell, nicht die strenge des Dienstes:
	// Sonst wären Dateien, die das Skript anlegt, nur für den Besitzer
	// lesbar.
	cmd := exec.CommandContext(ctx, "/bin/bash", "-c", "umask 022\n"+spec.Script)
	cmd.Dir = spec.Dir
	home := "/root"
	if spec.Owner != nil {
		home = spec.Owner.Home
	}
	cmd.Env = shellEnv(home)
	cmd.Stdin = nil // /dev/null
	cmd.Stdout, cmd.Stderr = out, out
	attr := &syscall.SysProcAttr{Setpgid: true}
	if spec.Owner != nil {
		groups := spec.Groups
		if groups == nil {
			groups = []uint32{}
		}
		attr.Credential = &syscall.Credential{Uid: spec.Owner.UID, Gid: spec.Owner.GID, Groups: groups}
	}
	cmd.SysProcAttr = attr
	cmd.Cancel = func() error {
		pid := cmd.Process.Pid
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		go func() {
			time.Sleep(delay)
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}()
		return nil
	}
	// Hält ein Hintergrundprozess des Skripts die Ausgabe offen, wartet
	// Wait nicht ewig darauf.
	cmd.WaitDelay = delay + 5*time.Second
	err := cmd.Run()
	// Was das Skript im Hintergrund gestartet hat, endet mit ihm: Sonst
	// liefe es unbemerkt weiter, im Dienst von HostDeck.
	if cmd.Process != nil {
		pid := cmd.Process.Pid
		if syscall.Kill(-pid, 0) == nil {
			io.WriteString(out, "Hintergrundprozesse des Befehls laufen noch; HostDeck beendet sie.\n")
			_ = syscall.Kill(-pid, syscall.SIGTERM)
			time.AfterFunc(delay, func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })
		}
	}
	if ctx.Err() != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return -1, ErrTimeout
	}
	if errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState != nil {
		return cmd.ProcessState.ExitCode(), nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	if err != nil {
		return -1, err
	}
	return 0, nil
}

// lookupAccount beschreibt den Benutzer, unter dem ein Befehl in dir läuft:
// der Besitzer des Ordners, wenn HostDeck root ist und der Ordner nicht
// root gehört, sonst HostDeck selbst.
func lookupAccount(dir string) (Account, error) {
	fi, err := os.Stat(dir)
	if err != nil {
		return Account{}, err
	}
	o := ownerOf(fi)
	if o == nil {
		name := "root"
		if os.Geteuid() != 0 {
			if u, err := user.Current(); err == nil {
				name = u.Username
			}
		}
		return Account{Name: name, Docker: os.Geteuid() == 0}, nil
	}
	acc := Account{Owner: o, Name: strconv.FormatUint(uint64(o.UID), 10)}
	u, err := user.LookupId(acc.Name)
	if err != nil {
		return acc, nil
	}
	acc.Name = u.Username
	dockerGID := ""
	if g, err := user.LookupGroup("docker"); err == nil {
		dockerGID = g.Gid
	}
	ids, _ := u.GroupIds()
	for _, id := range ids {
		n, err := strconv.ParseUint(id, 10, 32)
		if err != nil {
			continue
		}
		acc.Groups = append(acc.Groups, uint32(n))
		if g, err := user.LookupGroupId(id); err == nil {
			acc.GroupNames = append(acc.GroupNames, g.Name)
		}
		if id == dockerGID {
			acc.Docker = true
		}
	}
	if dockerGID != "" && dockerGID == strconv.FormatUint(uint64(o.GID), 10) {
		acc.Docker = true
	}
	return acc, nil
}
