// Package frontend embarque le build Vite (frontend/dist) dans le binaire.
package frontend

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var distFS embed.FS

// Dist renvoie le contenu de dist/ à la racine du FS.
func Dist() fs.FS {
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		panic(err)
	}
	return sub
}
