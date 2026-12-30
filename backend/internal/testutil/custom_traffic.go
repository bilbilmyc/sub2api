//go:build unit

package testutil

import (
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

// TrafficRedis gives the router acceptance test a private, temporary Redis.
func TrafficRedis(t *testing.T) *redis.Client {
	t.Helper()
	db := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: db.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return client
}
