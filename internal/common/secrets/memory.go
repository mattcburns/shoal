// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"context"
	"sync"
)

type Memory struct {
	mu    sync.RWMutex
	store map[string]Credential
}

func NewMemory() *Memory {
	return &Memory{store: make(map[string]Credential)}
}

func (m *Memory) Put(_ context.Context, ref string, cred Credential) error {
	if err := ValidateRef(ref); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.store[ref] = cred
	return nil
}

func (m *Memory) Get(_ context.Context, ref string) (Credential, error) {
	if err := ValidateRef(ref); err != nil {
		return Credential{}, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	c, ok := m.store[ref]
	if !ok {
		return Credential{}, ErrNotFound
	}
	return c, nil
}

func (m *Memory) Delete(_ context.Context, ref string) error {
	if err := ValidateRef(ref); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.store, ref)
	return nil
}
