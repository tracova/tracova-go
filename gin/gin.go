// Package tracovagin reports the panics and errors of a Gin application.
package tracovagin

import (
	"github.com/gin-gonic/gin"

	"github.com/tracova/tracova-go"
)

// Middleware gives every request its own scope, reports panics and what
// handlers add with c.Error, and counts release health. A panic goes on, so
// register it after gin.Recovery, which answers 500:
//
//	r := gin.New()
//	r.Use(gin.Recovery(), tracovagin.Middleware())
//
// In handlers pass c.Request.Context() to the tracova functions.
func Middleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		r, done := tracova.StartRequest(c.Request)
		c.Request = r
		if route := c.FullPath(); route != "" {
			tracova.SetRoute(r.Context(), r.Method, route)
		}
		defer func() {
			v := recover()
			if v == nil {
				// Binding errors are the client's mistake.
				for _, e := range c.Errors {
					if !e.IsType(gin.ErrorTypeBind) {
						tracova.CaptureError(r.Context(), e.Err)
					}
				}
			}
			done(c.Writer.Status(), v)
			if v != nil {
				panic(v)
			}
		}()
		c.Next()
	}
}
