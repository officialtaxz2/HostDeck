//go:build unix

package leistungstest

import (
	"context"
	"os/exec"
	"syscall"
	"time"
)

// freeBytes ist der freie Platz für normale Benutzer auf der Platte von dir,
// wie df ihn zeigt.
func freeBytes(dir string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}

// runGroup startet cmd in einer eigenen Prozessgruppe. Endet ctx, bekommt
// die ganze Gruppe SIGTERM (wie Strg+C im Terminal): Das Skript stoppt
// seine Messungen, schreibt die Übersicht und packt die ZIP. Nach grace
// folgt SIGKILL.
func runGroup(ctx context.Context, cmd *exec.Cmd, grace time.Duration) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	pid := cmd.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	t := time.NewTimer(grace)
	defer t.Stop()
	select {
	case err := <-done:
		return err
	case <-t.C:
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		return <-done
	}
}
