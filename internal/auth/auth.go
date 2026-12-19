// Package auth 管理各 provider 的登录状态与可用性。
package auth

import (
	"sync"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
)

// Manager 记录 provider 是否可执行需要登录的操作。
// 没有 Authenticator 的 provider 默认始终可用。
type Manager struct {
	mu        sync.RWMutex
	auths     map[string]provider.Authenticator
	available map[string]bool
	order     []string
}

func New(auths ...provider.Authenticator) *Manager {
	m := &Manager{
		auths:     make(map[string]provider.Authenticator, len(auths)),
		available: make(map[string]bool, len(auths)),
	}
	for _, a := range auths {
		name := a.Name()
		m.auths[name] = a
		m.order = append(m.order, name)
	}
	return m
}

func (m *Manager) Get(name string) (provider.Authenticator, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	a, ok := m.auths[name]
	return a, ok
}

func (m *Manager) Names() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return append([]string(nil), m.order...)
}

// State 区分尚未校验、无需登录、已登录和两种未登录状态。
func (m *Manager) State(name string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	a, ok := m.auths[name]
	if !ok {
		return "none"
	}
	loggedIn, known := m.available[name]
	switch {
	case !known:
		return "unknown"
	case loggedIn:
		return "ok"
	case a.Required():
		return "expired"
	default:
		return "guest"
	}
}

// Available 仅在已确认未登录时返回 false。
func (m *Manager) Available(name string) bool {
	state := m.State(name)
	return state != "expired" && state != "guest"
}

func (m *Manager) CanDownload(name string) bool {
	return m.State(name) != "expired"
}

// SetAvailable 更新状态并返回是否发生变化。
func (m *Manager) SetAvailable(name string, ok bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.auths[name]; !exists {
		return false
	}
	prev, known := m.available[name]
	m.available[name] = ok
	return !known || prev != ok
}
