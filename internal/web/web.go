// Package web serves the browser interface embedded in the LawQuery binary.
package web

import (
	"embed"
	"io/fs"
	"net/http"

	"github.com/gin-gonic/gin"
)

//go:embed static/assets
var files embed.FS

//go:embed static/index.html
var index []byte

// Register mounts the consultation interface and its static assets.
func Register(router *gin.Engine) {
	assets, err := fs.Sub(files, "static/assets")
	if err != nil {
		panic(err)
	}
	router.StaticFS("/assets", gin.OnlyFilesFS{FileSystem: http.FS(assets)})
	router.GET("/", func(c *gin.Context) {
		c.Header("Cache-Control", "no-cache")
		c.Data(http.StatusOK, "text/html; charset=utf-8", index)
	})
}
