package monitor

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
)

const hookKey = prefix + "feishu"

type credentials struct {
	Webhook string `json:"webhook"`
	Secret  string `json:"secret"`
}

// Same deployment secret as the video queue, with separate key material.
// Redis and all public API responses must never contain the plaintext hook.
func hookCipher(secret string) cipher.AEAD {
	if len(secret) < 32 {
		return nil
	}
	key, err := hkdf.Key(sha256.New, []byte(secret), nil, "sub2api/traffic/feishu/v1", 32)
	if err != nil {
		return nil
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil
	}
	box, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil
	}
	return box
}

func (m *monitor) destination(ctx context.Context) (*feishu, error) {
	if m.sender != nil || m.box == nil {
		return m.sender, nil
	}
	raw, err := m.db.Get(ctx, hookKey).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	plain, err := m.box.Open(nil, nil, raw, []byte(hookKey))
	var cred credentials
	if err != nil || json.Unmarshal(plain, &cred) != nil {
		return nil, errors.New("invalid Feishu binding")
	}
	f := newFeishu(cred.Webhook, cred.Secret)
	if f == nil {
		return nil, errors.New("invalid Feishu address")
	}
	return f, nil
}

func (m *monitor) bind(c *gin.Context) {
	if m.sender != nil || m.box == nil {
		response.Error(c, 409, "Feishu configuration is externally managed")
		return
	}
	var sealed []byte
	if c.Request.Method == http.MethodPut {
		var input credentials
		dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 2048))
		dec.DisallowUnknownFields()
		if dec.Decode(&input) != nil || dec.Decode(new(any)) != io.EOF {
			response.BadRequest(c, "Invalid configuration")
			return
		}
		input.Webhook = strings.TrimSpace(input.Webhook)
		input.Secret = strings.TrimSpace(input.Secret)
		if newFeishu(input.Webhook, input.Secret) == nil || len(input.Secret) > 256 || strings.ContainsAny(input.Secret, "\r\n") {
			response.BadRequest(c, "Invalid Feishu webhook or signing secret")
			return
		}
		plain, _ := json.Marshal(input)
		sealed = m.box.Seal(nil, nil, plain, []byte(hookKey)) // #nosec G407 -- NewGCMWithRandomNonce prepends its own nonce.
	}
	ctx := c.Request.Context()
	// Replacing a destination never opts the new group into notifications.
	err := m.db.Watch(ctx, func(tx *redis.Tx) error {
		r, err := m.rules(ctx)
		if err != nil {
			return err
		}
		r.Notify = false
		buf, _ := json.Marshal(r)
		_, err = tx.TxPipelined(ctx, func(p redis.Pipeliner) error {
			if sealed != nil {
				p.Set(ctx, hookKey, sealed, 0)
			} else {
				p.Del(ctx, hookKey)
			}
			p.Set(ctx, rulesKey, buf, 0)
			return nil
		})
		return err
	}, rulesKey, hookKey)
	if err != nil {
		response.Error(c, 503, "Cannot update Feishu configuration")
		return
	}
	response.Success(c, gin.H{"configured": sealed != nil})
}

func (m *monitor) testHook(c *gin.Context) {
	ctx := c.Request.Context()
	f, err := m.destination(ctx)
	if err != nil || f == nil {
		response.BadRequest(c, "Configure Feishu first")
		return
	}
	ok, err := m.db.SetNX(ctx, prefix+"test", 1, 10*time.Second).Result()
	if err != nil || !ok {
		response.Error(c, 429, "Try again in 10 seconds")
		return
	}
	if !f.sendText(ctx, time.Now(), "Sub2API 业务监控 · 飞书告警测试\n这是一条管理员手动发送的测试消息。") {
		response.Error(c, 502, "Feishu rejected the notification or timed out")
		return
	}
	response.Success(c, gin.H{"sent": true})
}
