package controller

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

type Dependencies struct {
	MySQL    func(context.Context) error
	Redis    func(context.Context) error
	Postgres func(context.Context) error
}

func New(deps Dependencies) *gin.Engine {
	router := gin.New()
	router.Use(gin.Recovery())
	_ = router.SetTrustedProxies(nil)

	router.GET("/health/live", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})
	router.GET("/health/ready", func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
		defer cancel()

		checks := []func(context.Context) error{deps.MySQL, deps.Redis, deps.Postgres}
		var healthy [3]bool
		var group sync.WaitGroup
		for i, check := range checks {
			group.Go(func() {
				healthy[i] = check != nil && check(ctx) == nil
			})
		}
		group.Wait()

		status, code := "ok", http.StatusOK
		if !healthy[0] || !healthy[1] {
			status, code = "unavailable", http.StatusServiceUnavailable
		} else if !healthy[2] {
			status = "degraded"
		}
		c.JSON(code, gin.H{
			"status":       status,
			"dependencies": gin.H{"mysql": healthy[0], "redis": healthy[1], "postgres": healthy[2]},
		})
	})

	return router
}
