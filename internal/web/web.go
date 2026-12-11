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

//go:embed static/landing.html
var landing []byte

// Register mounts the home page, consultation workspace and shared assets.
func Register(router *gin.Engine) {
	assets, err := fs.Sub(files, "static/assets")
	if err != nil {
		panic(err)
	}
	router.StaticFS("/assets", gin.OnlyFilesFS{FileSystem: http.FS(assets)})
	router.GET("/", page(landing))
	router.GET("/workspace", page(index))
}

func page(body []byte) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-cache")
		c.Data(http.StatusOK, "text/html; charset=utf-8", body)
	}
}
