package workspace

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

const cachePrefix = "lq:v1:"

type Cache struct {
	redis  *redis.Client
	secret []byte
}

func NewCache(ctx context.Context, db *sql.DB, client *redis.Client) (*Cache, error) {
	var secret []byte
	if err := db.QueryRowContext(ctx, `SELECT secret FROM workspace_keys WHERE singleton_id = 1`).Scan(&secret); err != nil {
		return nil, err
	}
	if len(secret) != 32 {
		return nil, errors.New("invalid workspace key")
	}
	return &Cache{redis: client, secret: secret}, nil
}

func (c *Cache) Subject(value string) string {
	digest := Digest(c.secret, "subject", value)
	return hex.EncodeToString(digest[:])
}

func (c *Cache) Request(subject, key string) [32]byte {
	return Digest(c.secret, "request", subject, key)
}

var bumpWindow = redis.NewScript(`
local used = redis.call('INCR', KEYS[1])
if used == 1 then redis.call('PEXPIRE', KEYS[1], ARGV[1]) end
return used
`)

func (c *Cache) Limit(ctx context.Context, dimension, value string, max int, window time.Duration) error {
	key := cachePrefix + "rate:workspace:" + dimension + ":" + c.Subject(value) + ":" +
		strconv.FormatInt(time.Now().UnixMilli()/window.Milliseconds(), 10)
	count, err := bumpWindow.Run(ctx, c.redis, []string{key}, window.Milliseconds()).Int()
	if err != nil {
		return err
	}
	if count > max {
		return ErrLimited
	}
	return nil
}

func (c *Cache) leaseKey(subject, conversation string) string {
	return cachePrefix + "lease:" + subject + ":" + conversation
}

func (c *Cache) acquire(ctx context.Context, subject string, run Run) error {
	ttl := time.Until(run.Deadline)
	if ttl <= 0 {
		return ErrBusy
	}
	ok, err := c.redis.SetNX(ctx, c.leaseKey(subject, run.ConversationID), run.ID, ttl).Result()
	if err == nil && !ok {
		return ErrBusy
	}
	return err
}

var releaseLease = redis.NewScript(`
if redis.call('GET', KEYS[1]) == ARGV[1] then return redis.call('DEL', KEYS[1]) end
return 0
`)

func (c *Cache) Release(ctx context.Context, subject string, run Run) error {
	return releaseLease.Run(ctx, c.redis, []string{c.leaseKey(subject, run.ConversationID)}, run.ID).Err()
}

func (c *Cache) preCancelKey(subject string, key [32]byte) string {
	return cachePrefix + "stop:" + subject + ":" + hex.EncodeToString(key[:])
}

func (c *Cache) preCancel(ctx context.Context, subject string, key [32]byte) error {
	return c.redis.Set(ctx, c.preCancelKey(subject, key), "1", preCancelTTL).Err()
}

func (c *Cache) wasCancelled(ctx context.Context, subject string, key [32]byte) (bool, error) {
	count, err := c.redis.Exists(ctx, c.preCancelKey(subject, key)).Result()
	return count > 0, err
}
