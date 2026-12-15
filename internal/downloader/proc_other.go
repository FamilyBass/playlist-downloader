//go:build !unix

package downloader

import "os/exec"

// Hors Unix (développement sous Windows) : arrêt simple du processus.
func setProcessGroup(*exec.Cmd) {}
