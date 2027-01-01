package gateway

// Credit to https://stackoverflow.com/questions/25484122/map-with-ttl-option-in-go

import (
	"errors"
	"fmt"
	"sync"
	"time"

	tableserver "github.com/ekotlikoff/gopoker/internal/server/backend"
)

type item struct {
	value      *tableserver.Player
	lastAccess int64
}

const defaultMaxSessions = 10000

// TTLMap is a map with a TTL and prevents duplicate usernames.
type TTLMap struct {
	m          map[string]*item
	usernames  map[string]struct{}
	maxEntries int
	l          sync.Mutex
	stopCh     chan struct{}
	stopOnce   sync.Once
}

// ErrUsernameTaken means the username is currently taken and unavailable for use.
var ErrUsernameTaken = errors.New("username taken")

// NewTTLMap creates a new map
func NewTTLMap(ln int, maxTTL int, gcFrequencySecs int) (m *TTLMap) {
	if gcFrequencySecs <= 0 {
		gcFrequencySecs = 10
	}
	m = &TTLMap{
		m:          make(map[string]*item, ln),
		usernames:  make(map[string]struct{}, ln),
		maxEntries: defaultMaxSessions,
		stopCh:     make(chan struct{}),
	}
	go func() {
		ticker := time.NewTicker(time.Second * time.Duration(gcFrequencySecs))
		defer ticker.Stop()
		for {
			select {
			case now := <-ticker.C:
				m.l.Lock()
				for k, v := range m.m {
					if now.Unix()-v.lastAccess > int64(maxTTL) {
						delete(m.m, k)
						delete(m.usernames, v.value.GetName())
					}
				}
				m.l.Unlock()
			case <-m.stopCh:
				return
			}
		}
	}()
	return
}

// Close stops the background expiration goroutine.
func (m *TTLMap) Close() {
	m.stopOnce.Do(func() {
		close(m.stopCh)
	})
}

// Len returns the length of the map
func (m *TTLMap) Len() int {
	m.l.Lock()
	defer m.l.Unlock()
	return len(m.m)
}

// Put puts key k and value v
func (m *TTLMap) Put(k string, v *tableserver.Player) error {
	m.l.Lock()
	defer m.l.Unlock()
	if _, ok := m.usernames[v.GetName()]; ok {
		return fmt.Errorf("%w: %s", ErrUsernameTaken, v.GetName())
	}
	if m.maxEntries > 0 && len(m.m) >= m.maxEntries {
		return errors.New("session cache capacity reached")
	}
	_, ok := m.m[k]
	if !ok {
		it := &item{value: v}
		it.lastAccess = time.Now().Unix()
		m.m[k] = it
		m.usernames[v.GetName()] = struct{}{}
	} else {
		return fmt.Errorf("failed to put key: %s, values: %s", k, v.GetName())
	}
	return nil
}

// Get gets value for key k
func (m *TTLMap) Get(k string) (v *tableserver.Player, err error) {
	m.l.Lock()
	defer m.l.Unlock()
	if it, ok := m.m[k]; ok {
		v = it.value
		it.lastAccess = time.Now().Unix()
	} else {
		err = errors.New("failed to get")
	}
	return

}

// Touch refreshes the last-access timestamp for key k if present.
func (m *TTLMap) Touch(k string) {
	m.l.Lock()
	defer m.l.Unlock()
	if it, ok := m.m[k]; ok {
		it.lastAccess = time.Now().Unix()
	}
}

// Refresh updates the key k to newk
func (m *TTLMap) Refresh(k, newk string) error {
	m.l.Lock()
	defer m.l.Unlock()
	it, ok := m.m[k]
	if ok {
		it.lastAccess = time.Now().Unix()
	}
	if _, newok := m.m[newk]; !newok && ok {
		m.m[newk] = it
		delete(m.m, k)
	} else {
		return errors.New("failed to refresh key")
	}
	return nil
}
