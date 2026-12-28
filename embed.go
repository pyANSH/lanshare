// SPDX-License-Identifier: MIT

// Package lanshare holds the viewer page. web/ is its single source; it is
// embedded here so the Windows build is one executable.
package lanshare

import (
	"embed"
	"io/fs"
	"os"
)

// Web is the viewer page, under "web/". Tests and package.json are left out.
//
//go:embed web/index.html web/app.js web/lib.js web/mp4.js web/style.css
var Web embed.FS

// WebFS is the page's root. LANSHARE_WEB_DIR serves a directory instead
// (development); symlinks cannot lead outside it.
func WebFS() fs.FS {
	if dir := os.Getenv("LANSHARE_WEB_DIR"); dir != "" {
		return dirFS(dir)
	}
	sub, err := fs.Sub(Web, "web")
	if err != nil {
		panic(err) // "web" is a valid, embedded path
	}
	return sub
}

// dirFS is os.DirFS confined by os.Root, without keeping the directory open
// (which on Windows would stop it being renamed or deleted).
type dirFS string

// Open implements fs.FS.
func (d dirFS) Open(name string) (fs.File, error) {
	root, err := os.OpenRoot(string(d))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.FS().Open(name)
}
