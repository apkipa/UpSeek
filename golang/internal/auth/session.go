package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
)

// Session is the redis-core payload stored under upseek:sess:{id}.
type Session struct {
	UserID   uint64 `json:"user_id"`
	Username string `json:"username"`
	Role     string `json:"role"`
	IssuedAt int64  `json:"issued_at"`
}

var ErrSessionNotFound = errors.New("session not found")

type Sessions struct {
	rdb *redis.Client
	ttl time.Duration
}

func NewSessions(rdb *redis.Client, ttl time.Duration) *Sessions {
	return &Sessions{rdb: rdb, ttl: ttl}
}

const sessionPrefix = "upseek:sess:"

// Create returns a 32-byte random hex session id and stores the session.
func (s *Sessions) Create(ctx context.Context, sess Session) (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	id := hex.EncodeToString(raw[:])
	sess.IssuedAt = time.Now().Unix()

	payload, err := json.Marshal(sess)
	if err != nil {
		return "", err
	}
	if err := s.rdb.Set(ctx, sessionPrefix+id, payload, s.ttl).Err(); err != nil {
		return "", err
	}
	return id, nil
}

func (s *Sessions) Get(ctx context.Context, id string) (Session, error) {
	if id == "" {
		return Session{}, ErrSessionNotFound
	}
	raw, err := s.rdb.Get(ctx, sessionPrefix+id).Bytes()
	if errors.Is(err, redis.Nil) {
		return Session{}, ErrSessionNotFound
	}
	if err != nil {
		return Session{}, err
	}
	var sess Session
	if err := json.Unmarshal(raw, &sess); err != nil {
		return Session{}, err
	}
	return sess, nil
}

func (s *Sessions) Delete(ctx context.Context, id string) error {
	if id == "" {
		return nil
	}
	return s.rdb.Del(ctx, sessionPrefix+id).Err()
}

// DeleteUser removes every session belonging to one user, which is how an
// administrator disables an account without waiting for the TTL (§1.3).
func (s *Sessions) DeleteUser(ctx context.Context, userID uint64) (int, error) {
	return s.DeleteUserExcept(ctx, userID, "")
}

// DeleteUserExcept revokes a user's sessions while preserving keepID. Password
// changes use it to sign out other devices without interrupting the browser
// that performed the change; an empty keepID behaves like DeleteUser.
func (s *Sessions) DeleteUserExcept(ctx context.Context, userID uint64, keepID string) (int, error) {
	var (
		cursor  uint64
		deleted int
	)
	keepKey := ""
	if keepID != "" {
		keepKey = sessionPrefix + keepID
	}
	for {
		keys, next, err := s.rdb.Scan(ctx, cursor, sessionPrefix+"*", 200).Result()
		if err != nil {
			return deleted, err
		}
		for _, key := range keys {
			if key == keepKey {
				continue
			}
			raw, err := s.rdb.Get(ctx, key).Bytes()
			if err != nil {
				continue
			}
			var sess Session
			if json.Unmarshal(raw, &sess) != nil || sess.UserID != userID {
				continue
			}
			if err := s.rdb.Del(ctx, key).Err(); err == nil {
				deleted++
			}
		}
		cursor = next
		if cursor == 0 {
			return deleted, nil
		}
	}
}

// RoleRank orders VIEWER < MEMBER < ADMIN for the RBAC check.
func RoleRank(role string) int {
	switch role {
	case "ADMIN":
		return 3
	case "MEMBER":
		return 2
	case "VIEWER":
		return 1
	}
	return 0
}
