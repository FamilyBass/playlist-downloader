//go:build linux || darwin

package jobs

import "syscall"

// FreeSpace renvoie l'espace disque disponible (pour un utilisateur non root).
func FreeSpace(path string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}
