// Package web 内嵌前端静态资源。
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:web
var assets embed.FS

// FS 返回站点根目录。
func FS() fs.FS {
	sub, err := fs.Sub(assets, "web")
	if err != nil {
		panic(err)
	}
	return sub
}
