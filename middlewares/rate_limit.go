package middlewares

import (
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"flow-talk/responses"

	"github.com/gin-gonic/gin"
)

// RateLimitByIP 为一个路由组计数。临时记录定期清理并有硬上限，
// 反向代理环境应配置可信代理列表，让 ClientIP 使用网关提供的来源。
func RateLimitByIP(maxRequests int, window time.Duration) gin.HandlerFunc {
	type usage struct {
		hits    int
		expires time.Time
	}
	const maxEntries = 10000
	var mutex sync.Mutex
	entries := make(map[string]usage)
	var nextSweep time.Time

	return func(c *gin.Context) {
		now, key := time.Now(), c.ClientIP()
		mutex.Lock()
		if !now.Before(nextSweep) || len(entries) >= maxEntries {
			for address, entry := range entries {
				if !now.Before(entry.expires) {
					delete(entries, address)
				}
			}
			nextSweep = now.Add(window)
		}
		entry, exists := entries[key]
		allowed := (exists || len(entries) < maxEntries)
		if allowed {
			if !now.Before(entry.expires) {
				entry = usage{expires: now.Add(window)}
			}
			allowed = entry.hits < maxRequests
			if allowed {
				entry.hits++
				entries[key] = entry
			}
		}
		mutex.Unlock()

		if !allowed {
			c.Header("Retry-After", strconv.Itoa(int(math.Ceil(window.Seconds()))))
			responses.Abort(c, http.StatusTooManyRequests, "请求频繁，请稍后重试")
			return
		}
		c.Next()
	}
}
