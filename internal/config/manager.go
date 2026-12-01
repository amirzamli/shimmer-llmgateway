package config

import "sync"

// ConfigManager holds the live config and supports atomic swap and reload hooks.
type ConfigManager struct {
	mu     sync.RWMutex
	config *Config
	hooks  []func(*Config)
}

func New(c *Config) *ConfigManager {
	return &ConfigManager{config: c}
}

func (m *ConfigManager) Get() *Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.config
}

func (m *ConfigManager) OnReload(hook func(*Config)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.hooks = append(m.hooks, hook)
}

// Swap validates and atomically replaces the live config, then invokes reload hooks.
func (m *ConfigManager) Swap(c *Config) error {
	if err := Validate(c); err != nil {
		return err
	}
	c.index()

	m.mu.Lock()
	m.config = c
	hooks := append([]func(*Config){}, m.hooks...)
	m.mu.Unlock()

	for _, h := range hooks {
		h(c)
	}
	return nil
}

func (m *ConfigManager) Load(path string) error {
	c, err := Load(path)
	if err != nil {
		return err
	}
	return m.Swap(c)
}

// Update validates, atomically persists c to path, and swaps it in.
func (m *ConfigManager) Update(path string, c *Config) error {
	if err := Validate(c); err != nil {
		return err
	}
	if err := WriteFile(path, c); err != nil {
		return err
	}
	return m.Swap(c)
}
