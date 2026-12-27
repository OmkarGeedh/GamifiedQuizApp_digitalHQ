package middleware

import (
	"context"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// RequestTimeout gives every request a deadline. The repo layer already passes
// the request context to GORM, so a stuck query is cancelled and its connection
// goes back to the pool. Billing calls Google and gets longer; sockets get none.
func RequestTimeout(normal, billing time.Duration) gin.HandlerFunc {
	return func(c *gin.Context) {
		path := strings.TrimPrefix(c.Request.URL.Path, "/api/v1")
		if path == "/ws" || strings.HasPrefix(path, "/ws/") {
			c.Next()
			return
		}
		d := normal
		if strings.HasPrefix(path, "/billing") {
			d = billing
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), d)
		defer cancel()
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	}
}
