//go:build !linux && !darwin && !windows

package jobs

import "errors"

// FreeSpace n'est pas disponible sur cette plateforme : le contrôle est ignoré.
func FreeSpace(string) (uint64, error) { return 0, errors.New("non pris en charge") }
