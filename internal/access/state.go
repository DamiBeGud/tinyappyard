package access

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"sync"
	"time"
)

const workspaceTTL = 12 * time.Hour

type ticket struct {
	appID     string
	slug      string
	parent    string
	returnTo  string
	userToken string
	csrf      string
	browser   string
	otpID     string
	userID    string
	expires   time.Time
}

type ticketStore struct {
	mu       sync.Mutex
	entries  map[[32]byte]ticket
	capacity int
	swept    time.Time
}

func newStore(capacity int) *ticketStore {
	return &ticketStore{entries: make(map[[32]byte]ticket), capacity: capacity}
}

func (s *ticketStore) put(value ticket) string {
	key := rand.Text()
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if now.Sub(s.swept) >= time.Minute || len(s.entries) >= s.capacity {
		for hash, entry := range s.entries {
			if !now.Before(entry.expires) {
				delete(s.entries, hash)
			}
		}
		s.swept = now
	}
	if len(s.entries) >= s.capacity {
		return ""
	}
	s.entries[sha256.Sum256([]byte(key))] = value
	return key
}

func (s *ticketStore) get(key string) (ticket, bool) {
	return s.take(key, func(ticket) bool { return false })
}

// take consumes entries only when the caller's binding checks pass.
func (s *ticketStore) take(key string, consume func(ticket) bool) (ticket, bool) {
	if key == "" {
		return ticket{}, false
	}
	hash := sha256.Sum256([]byte(key))
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, found := s.entries[hash]
	if !found || !time.Now().Before(entry.expires) {
		delete(s.entries, hash)
		return ticket{}, false
	}
	if consume(entry) {
		delete(s.entries, hash)
	}
	return entry, true
}

func (s *ticketStore) remove(key string) {
	s.take(key, func(ticket) bool { return true })
}

func matches(a, b string) bool {
	return a != "" && b != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

type bucket struct {
	count   int
	expires time.Time
}

type attempts struct {
	mu      sync.Mutex
	buckets map[string]bucket
	swept   time.Time
}

func (a *attempts) allow(key string, limit int, period time.Duration) bool {
	now := time.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.buckets == nil {
		a.buckets = make(map[string]bucket)
	}
	if now.Sub(a.swept) >= time.Minute {
		for key, value := range a.buckets {
			if !now.Before(value.expires) {
				delete(a.buckets, key)
			}
		}
		a.swept = now
	}
	value := a.buckets[key]
	if !now.Before(value.expires) {
		if len(a.buckets) >= 8192 && value.expires.IsZero() {
			return false
		}
		value = bucket{expires: now.Add(period)}
	}
	if value.count >= limit {
		return false
	}
	value.count++
	a.buckets[key] = value
	return true
}
