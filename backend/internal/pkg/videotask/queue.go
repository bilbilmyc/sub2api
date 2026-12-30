package videotask

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

const (
	queueKey       = "video:ops:v1:pending"
	payloadPrefix  = "video:ops:v1:envelope:"
	QueueTimeout   = 30 * time.Minute
	maxQueued      = 256
	maxGroupQueued = 128
	maxKeyQueued   = 64
	maxQueuedBytes = 64 << 20
)

var ErrQueueFull = errors.New("video_queue_full")

// Only waiting jobs have an envelope. The encryption key is derived locally
// and shared across instances with the same deployment secret.
type Queue struct {
	store  Store
	aead   cipher.AEAD
	worker string
}

func NewQueue(s Store, secret string) (*Queue, error) {
	if len(secret) < 32 {
		return nil, errors.New("video queue requires a stable deployment secret")
	}
	key, err := hkdf.Key(sha256.New, []byte(secret), nil, "sub2api/video-queue/v1", 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &Queue{s, aead, uuid.NewString()}, nil
}

func (q *Queue) Submit(ctx context.Context, owner Owner, idem string, body []byte, info Info, payload []byte) (Task, *Lease, error) {
	if info.Sync || len(payload) == 0 {
		return Task{}, nil, ErrConflict
	}
	return q.store.start(ctx, owner, idem, body, info, q, payload)
}

// KEYS: active leases, limits, pending FIFO. A saturated customer cannot
// block another group. Expired envelopes never consume a waiting slot.
const capacityLua = `
local now=tonumber(ARGV[1])
local function limit(k,def)
 return tonumber(redis.call('HGET',KEYS[2],k) or def)
end
redis.call('ZREMRANGEBYSCORE',KEYS[1],'-inf',now)
local active=redis.call('ZRANGE',KEYS[1],0,-1)
local groups,keys={},{}
local function inc(t,k) t[k]=(t[k] or 0)+1 end
for _,token in ipairs(active) do
 local g,k=string.match(token,'^(%d+):(%d+):')
 if g then inc(groups,g) inc(keys,k) end
end
local maximum=math.min(limit('global',ARGV[2]),tonumber(ARGV[2]))
local groupDefault=limit('group',ARGV[3])
local keyDefault=limit('key',ARGV[4])
local function capacity(g,k)
 if #active>=maximum then return -1 end
 if (groups[g] or 0)>=limit('groups:'..g,groupDefault) then return -2 end
 if (keys[k] or 0)>=limit('keys:'..k,keyDefault) then return -3 end
 return 1
end
local function waiting()
 local n,bytes=0,0
 local byGroup,byKey={},{}
 local first=nil
 for _,entry in ipairs(redis.call('LRANGE',KEYS[3],0,-1)) do
  local g,k,gen,u,id,worker,size=string.match(entry,'^(%d+):(%d+):([^:]+):(%d+):([^:]+):([^:]+):(%d+)$')
  if not g or redis.call('EXISTS',ARGV[5]..entry)==0 then
   redis.call('LREM',KEYS[3],1,entry)
  else
   n=n+1
   bytes=bytes+tonumber(size)
   inc(byGroup,g) inc(byKey,k)
   if not first and (worker=='any' or worker==ARGV[6]) and capacity(g,k)==1 then
    first={entry,g,k,u,id,gen}
   end
  end
 end
 return first,n,bytes,byGroup,byKey
end
`

func (s Store) capacityArgs(now time.Time, worker string) []any {
	return []any{now.UnixMilli(), MaxConcurrent, DefaultGroup, DefaultKey, payloadPrefix, worker}
}

// A single Redis operation promotes the oldest runnable entry, acquires
// all three slots and destroys the envelope. A lost reply must never cause
// automatic replay after an upstream may have accepted a billable request.
var claim = redis.NewScript(`
if redis.call('LLEN',KEYS[3])==0 then return nil end
` + capacityLua + `
if #active>=maximum then return nil end
local first=waiting()
if not first then return nil end
local token,g,k,u,id,gen=unpack(first)
local taskKey='video:task:v1:'..u..':'..k..':'..g..':'..id
local raw=redis.call('GET',taskKey)
local envelope=redis.call('GET',ARGV[5]..token)
if not raw or not envelope or not string.find(raw,'"generation":"'..gen..'"',1,true) then
 redis.call('LREM',KEYS[3],1,token)
 redis.call('DEL',ARGV[5]..token)
 return nil
end
local running,n=string.gsub(raw,'"status":"queued"','"status":"processing","started_at":'..math.floor(now/1000),1)
if n~=1 then return nil end
redis.call('SET',taskKey,running,'KEEPTTL')
redis.call('ZADD',KEYS[1],now+tonumber(ARGV[7]),token)
redis.call('PEXPIRE',KEYS[1],ARGV[7])
local detail=ARGV[8]..token
if redis.call('EXISTS',detail)==1 then
 redis.call('HSET',detail,'status','processing','stage','accepted','running_ms',ARGV[1])
end
redis.call('LREM',KEYS[3],1,token)
redis.call('DEL',ARGV[5]..token)
return {token,g,k,u,running,envelope}
`)

type Job struct {
	Owner   Owner
	Lease   *Lease
	ID      string
	Payload []byte
}

func (q *Queue) Claim(ctx context.Context) (*Job, error) {
	args := append(q.store.capacityArgs(time.Now(), q.worker), (Timeout + time.Minute).Milliseconds(), detailPrefix)
	values, err := claim.Run(ctx, q.store.Redis, []string{activeKey, limitsKey, queueKey}, args...).StringSlice()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(values) != 6 {
		return nil, ErrConflict
	}
	token := values[0]
	var owner Owner
	if _, err = fmt.Sscan(values[1]+" "+values[2]+" "+values[3], &owner.GroupID, &owner.KeyID, &owner.UserID); err != nil {
		return nil, err
	}
	raw := []byte(values[4])
	var rec record
	if err = json.Unmarshal(raw, &rec); err != nil {
		return nil, err
	}
	lease := &Lease{store: q.store, key: key(owner, rec.ID), initial: raw, record: rec, tracker: &Tracker{store: q.store, token: token}}
	plain, err := q.aead.Open(nil, nil, []byte(values[5]), []byte(token))
	if err != nil {
		if publishErr := lease.Finish(ctx, nil, &Failure{"queue_unavailable", 503}); publishErr != nil {
			return nil, publishErr
		}
		return nil, errors.New("unreadable video queue envelope")
	}
	return &Job{owner, lease, rec.ID, plain}, nil
}
