//go:build unix

package downloader

import (
	"os/exec"
	"syscall"
)

// setProcessGroup place le processus dans son propre groupe : l'annulation
// tue aussi ses enfants (le binaire autonome de yt-dlp lance un sous-processus).
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
