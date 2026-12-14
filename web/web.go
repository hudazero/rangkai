// Package web berisi UI web statis yang ikut tertanam di binary.
package web

import (
	"embed"
	"io/fs"
)

//go:embed static
var files embed.FS

// Static mengembalikan isi folder static sebagai root situs.
func Static() fs.FS {
	sub, err := fs.Sub(files, "static")
	if err != nil {
		panic(err) // hanya terjadi bila folder static tidak ada saat build
	}
	return sub
}
