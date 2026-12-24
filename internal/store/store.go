// Package store persists concord's in-flight state in Dragonfly (a
// Redis-compatible store). It exposes narrow interfaces so the coordination
// service depends on behaviour, not on the client library.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// ReadHashStore persists the content hash each actor observed at its last read
// of a path — the basis for the version check.
type ReadHashStore interface {
	// PutReadHash records that actorID last read path with the given hash.
	PutReadHash(ctx context.Context, actorID, path, hash string) error
	// GetReadHash returns the recorded hash for (actorID, path). found is false
	// when the actor has no recorded read of the path.
	GetReadHash(ctx context.Context, actorID, path string) (hash string, found bool, err error)
}

// unitSep separates the actor id from the path in a key so the two can never
// collide regardless of their contents.
const unitSep = "\x1f"

func readHashKey(actorID, path string) string {
	return "readhash:" + actorID + unitSep + path
}

// RedisStore is a Dragonfly/Redis-backed store for both read-hashes and intent
// records.
type RedisStore struct {
	client    *redis.Client
	intentTTL time.Duration
	onExpire  func(actorID string)
}

// StoreOption configures a RedisStore.
type StoreOption func(*RedisStore)

// WithExpiryObserver registers a callback invoked once per intent record found
// expired-and-evicted during a ListIntents scan. It is how intent expiry is
// surfaced without a reaper (ADR-0002): expiry is noticed lazily on the read
// path. The callback runs SYNCHRONOUSLY inside ListIntents — i.e. on the
// QueryIntent RPC path and the metrics-scrape path — so it MUST NOT block: it
// would otherwise put telemetry on the coordination latency path, which ADR-0009
// forbids.
func WithExpiryObserver(f func(actorID string)) StoreOption {
	return func(s *RedisStore) { s.onExpire = f }
}

// NewRedisStore connects to a Dragonfly instance at addr (host:port). intentTTL
// is the silence window after which an untouched intent record expires;
// read-hashes are never expired.
func NewRedisStore(addr string, intentTTL time.Duration, opts ...StoreOption) *RedisStore {
	s := &RedisStore{
		client:    redis.NewClient(&redis.Options{Addr: addr}),
		intentTTL: intentTTL,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Ping issues a Redis PING; nil means Dragonfly is reachable.
func (s *RedisStore) Ping(ctx context.Context) error { return s.client.Ping(ctx).Err() }

// Close releases the underlying client.
func (s *RedisStore) Close() error { return s.client.Close() }

var _ ReadHashStore = (*RedisStore)(nil)

// PutReadHash stores the read-hash with no expiry: the version check holds
// nothing on a timer (ADR-0002); a stale read-hash only forces a harmless
// re-read by that actor.
func (s *RedisStore) PutReadHash(ctx context.Context, actorID, path, hash string) error {
	return s.client.Set(ctx, readHashKey(actorID, path), hash, 0).Err()
}

// GetReadHash returns the recorded read-hash, or found=false when there is none.
func (s *RedisStore) GetReadHash(ctx context.Context, actorID, path string) (string, bool, error) {
	v, err := s.client.Get(ctx, readHashKey(actorID, path)).Result()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return v, true, nil
}

// IntentRecord is an actor's advisory footprint: its predicted scope plus the
// paths it has actually touched.
type IntentRecord struct {
	ActorID        string   `json:"actor_id"`
	IntentText     string   `json:"intent_text"`
	PredictedPaths []string `json:"predicted_paths"`
	ActualPaths    []string `json:"actual_paths"`
}

// IntentStore persists advisory intent records and enumerates the active ones.
// Every write refreshes the record's silence timer.
type IntentStore interface {
	// PutPredicted writes an actor's predicted footprint, replacing any existing
	// record for that actor.
	PutPredicted(ctx context.Context, actorID, intentText string, predictedPaths []string) error
	// AppendActual adds a path to the actor's actual footprint, creating the
	// record if none exists yet.
	AppendActual(ctx context.Context, actorID, path string) error
	// ListIntents returns every active intent record.
	ListIntents(ctx context.Context) ([]IntentRecord, error)
}

const intentSetKey = "intents"

// intentKey holds the predicted footprint (JSON); actualKey holds the actual
// footprint as a Redis set, so appends are atomic (SADD) and never race.
func intentKey(actorID string) string { return "intent:" + actorID }
func actualKey(actorID string) string { return "intent:" + actorID + ":actual" }

var _ IntentStore = (*RedisStore)(nil)

// PutPredicted stores the predicted footprint and clears the actual one, so a
// re-registered actor's earlier paths never show up as divergence.
func (s *RedisStore) PutPredicted(ctx context.Context, actorID, intentText string, predictedPaths []string) error {
	b, err := json.Marshal(IntentRecord{ActorID: actorID, IntentText: intentText, PredictedPaths: predictedPaths})
	if err != nil {
		return err
	}
	pipe := s.client.TxPipeline()
	pipe.Set(ctx, intentKey(actorID), b, s.intentTTL)
	pipe.Del(ctx, actualKey(actorID))
	pipe.SAdd(ctx, intentSetKey, actorID)
	_, err = pipe.Exec(ctx)
	return err
}

// AppendActual adds path to the actor's actual footprint and refreshes the
// silence timer. SADD is atomic and set-valued, so concurrent appends neither
// race nor duplicate.
func (s *RedisStore) AppendActual(ctx context.Context, actorID, path string) error {
	pipe := s.client.TxPipeline()
	pipe.SAdd(ctx, actualKey(actorID), path)
	pipe.Expire(ctx, actualKey(actorID), s.intentTTL)
	pipe.Expire(ctx, intentKey(actorID), s.intentTTL) // refresh the predicted doc if present
	pipe.SAdd(ctx, intentSetKey, actorID)
	_, err := pipe.Exec(ctx)
	return err
}

// ListIntents loads every active intent record, combining the predicted doc and
// the actual set. An id lingering in the active set whose keys have both expired
// is skipped.
func (s *RedisStore) ListIntents(ctx context.Context) ([]IntentRecord, error) {
	ids, err := s.client.SMembers(ctx, intentSetKey).Result()
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, nil
	}

	pipe := s.client.Pipeline()
	gets := make([]*redis.StringCmd, len(ids))
	actuals := make([]*redis.StringSliceCmd, len(ids))
	for i, id := range ids {
		gets[i] = pipe.Get(ctx, intentKey(id))
		actuals[i] = pipe.SMembers(ctx, actualKey(id))
	}
	if _, err := pipe.Exec(ctx); err != nil && !errors.Is(err, redis.Nil) {
		return nil, err // redis.Nil is expected for a missing predicted doc
	}

	out := make([]IntentRecord, 0, len(ids))
	var expired []string
	for i, id := range ids {
		var rec IntentRecord
		raw, err := gets[i].Bytes()
		noPredicted := errors.Is(err, redis.Nil)
		if err != nil && !noPredicted {
			return nil, fmt.Errorf("read predicted footprint of %q: %w", id, err)
		}
		if !noPredicted {
			if err := json.Unmarshal(raw, &rec); err != nil {
				return nil, fmt.Errorf("decode predicted footprint of %q: %w", id, err)
			}
		}
		// Exec reports only the first failed command, and a missing predicted doc
		// counts as one, so each reply is checked here.
		actual, err := actuals[i].Result()
		if err != nil {
			return nil, fmt.Errorf("read actual footprint of %q: %w", id, err)
		}
		rec.ActorID = id
		rec.ActualPaths = actual
		if noPredicted && len(actual) == 0 { // a stored set is never empty
			// Both keys have expired; evict the stale id from the active set so it
			// does not accumulate and get re-scanned on every query. Self-healing
			// on the read path, in the spirit of the no-reaper design (ADR-0002):
			// Redis expiry clears the records, this clears the index.
			expired = append(expired, id)
			continue
		}
		out = append(out, rec)
	}
	if len(expired) > 0 {
		evicted, err := s.evictExpired(ctx, expired)
		if err != nil {
			return nil, err
		}
		if s.onExpire != nil {
			for _, id := range evicted {
				s.onExpire(id)
			}
		}
	}
	return out, nil
}

// evictScript drops ids from the active set (KEYS[1]) and returns those it
// removed. It re-checks both of an id's record keys inside the script because a
// write may have landed since the caller read them as expired.
var evictScript = redis.NewScript(`
local evicted = {}
for i, id in ipairs(ARGV) do
	if redis.call('EXISTS', KEYS[2*i], KEYS[2*i+1]) == 0 and redis.call('SREM', KEYS[1], id) == 1 then
		evicted[#evicted+1] = id
	end
end
return evicted`)

func (s *RedisStore) evictExpired(ctx context.Context, ids []string) ([]string, error) {
	keys := []string{intentSetKey}
	args := make([]any, len(ids))
	for i, id := range ids {
		keys = append(keys, intentKey(id), actualKey(id))
		args[i] = id
	}
	return evictScript.Run(ctx, s.client, keys, args...).StringSlice()
}
