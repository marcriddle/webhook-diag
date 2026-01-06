package config

import (
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fsnotify/fsnotify"
	"gopkg.in/yaml.v3"
)

// HTTPMode defines the HTTP protocol behavior
type HTTPMode string

const (
	HTTPModeHTTP2         HTTPMode = "http2"
	HTTPModeHTTP11Close   HTTPMode = "http11-close"
	HTTPModeHTTP11KeepAlive HTTPMode = "http11-keepalive"
)

// TCPKeepalive configuration
type TCPKeepalive struct {
	Enabled  bool          `yaml:"enabled"`
	Idle     time.Duration `yaml:"idle"`
	Interval time.Duration `yaml:"interval"`
	Count    int           `yaml:"count"`
}

// Config holds all server configuration
type Config struct {
	// HTTP Protocol Mode
	HTTPMode HTTPMode `yaml:"httpMode"`

	// TCP Keepalive Settings
	TCPKeepalive TCPKeepalive `yaml:"tcpKeepalive"`

	// Response Behavior
	ResponseDelay time.Duration `yaml:"responseDelay"`
	IdleTimeout   time.Duration `yaml:"idleTimeout"`
	ReadTimeout   time.Duration `yaml:"readTimeout"`
	WriteTimeout  time.Duration `yaml:"writeTimeout"`

	// TLS Settings
	TLSMinVersion     string `yaml:"tlsMinVersion"`
	TLSSessionTickets bool   `yaml:"tlsSessionTickets"`

	// Logging
	LogLevel   string `yaml:"logLevel"`
	LogHeaders bool   `yaml:"logHeaders"`
	LogTiming  bool   `yaml:"logTiming"`
}

// DefaultConfig returns a config with sensible defaults
func DefaultConfig() *Config {
	return &Config{
		HTTPMode: HTTPModeHTTP2,
		TCPKeepalive: TCPKeepalive{
			Enabled:  true,
			Idle:     15 * time.Second,
			Interval: 15 * time.Second,
			Count:    9,
		},
		ResponseDelay:     0,
		IdleTimeout:       60 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		TLSMinVersion:     "1.2",
		TLSSessionTickets: true,
		LogLevel:          "debug",
		LogHeaders:        true,
		LogTiming:         true,
	}
}

// Manager handles configuration loading and hot-reload
type Manager struct {
	configPath string
	config     atomic.Pointer[Config]
	watcher    *fsnotify.Watcher
	callbacks  []func(*Config)
	mu         sync.RWMutex
	stopCh     chan struct{}
	logger     *slog.Logger
}

// NewManager creates a new configuration manager
func NewManager(configPath string, logger *slog.Logger) (*Manager, error) {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}

	m := &Manager{
		configPath: configPath,
		watcher:    watcher,
		stopCh:     make(chan struct{}),
		logger:     logger,
	}

	// Load initial config
	cfg, err := m.loadConfig()
	if err != nil {
		// If config file doesn't exist, use defaults
		if os.IsNotExist(err) {
			logger.Info("config file not found, using defaults", "path", configPath)
			cfg = DefaultConfig()
		} else {
			watcher.Close()
			return nil, err
		}
	}
	m.config.Store(cfg)

	return m, nil
}

// loadConfig reads and parses the config file
func (m *Manager) loadConfig() (*Config, error) {
	data, err := os.ReadFile(m.configPath)
	if err != nil {
		return nil, err
	}

	cfg := DefaultConfig()
	if err := yaml.Unmarshal(data, cfg); err != nil {
		return nil, err
	}

	return cfg, nil
}

// Get returns the current configuration
func (m *Manager) Get() *Config {
	return m.config.Load()
}

// OnChange registers a callback to be called when config changes
func (m *Manager) OnChange(callback func(*Config)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.callbacks = append(m.callbacks, callback)
}

// StartWatching begins watching the config file for changes
func (m *Manager) StartWatching() error {
	// Watch the directory (for ConfigMap atomic updates via symlink)
	dir := filepath.Dir(m.configPath)
	if err := m.watcher.Add(dir); err != nil {
		return err
	}

	go m.watchLoop()
	return nil
}

func (m *Manager) watchLoop() {
	// Debounce timer for rapid events
	var debounceTimer *time.Timer
	debounceDelay := 100 * time.Millisecond

	for {
		select {
		case event, ok := <-m.watcher.Events:
			if !ok {
				return
			}

			// ConfigMap updates show as CREATE on the symlink or data directory
			if event.Has(fsnotify.Create) || event.Has(fsnotify.Write) {
				// Debounce rapid events
				if debounceTimer != nil {
					debounceTimer.Stop()
				}
				debounceTimer = time.AfterFunc(debounceDelay, func() {
					m.reloadConfig()
				})
			}

		case err, ok := <-m.watcher.Errors:
			if !ok {
				return
			}
			m.logger.Error("config watcher error", "error", err)

		case <-m.stopCh:
			return
		}
	}
}

func (m *Manager) reloadConfig() {
	m.logger.Info("reloading configuration", "path", m.configPath)

	cfg, err := m.loadConfig()
	if err != nil {
		m.logger.Error("failed to reload config", "error", err)
		return
	}

	oldCfg := m.config.Swap(cfg)

	// Log what changed
	m.logConfigChanges(oldCfg, cfg)

	// Notify callbacks
	m.mu.RLock()
	callbacks := make([]func(*Config), len(m.callbacks))
	copy(callbacks, m.callbacks)
	m.mu.RUnlock()

	for _, cb := range callbacks {
		cb(cfg)
	}
}

func (m *Manager) logConfigChanges(old, new *Config) {
	if old.HTTPMode != new.HTTPMode {
		m.logger.Info("config changed", "field", "httpMode", "old", old.HTTPMode, "new", new.HTTPMode)
	}
	if old.ResponseDelay != new.ResponseDelay {
		m.logger.Info("config changed", "field", "responseDelay", "old", old.ResponseDelay, "new", new.ResponseDelay)
	}
	if old.TCPKeepalive.Enabled != new.TCPKeepalive.Enabled {
		m.logger.Info("config changed", "field", "tcpKeepalive.enabled", "old", old.TCPKeepalive.Enabled, "new", new.TCPKeepalive.Enabled)
	}
	if old.TLSSessionTickets != new.TLSSessionTickets {
		m.logger.Info("config changed", "field", "tlsSessionTickets", "old", old.TLSSessionTickets, "new", new.TLSSessionTickets)
	}
	if old.LogLevel != new.LogLevel {
		m.logger.Info("config changed", "field", "logLevel", "old", old.LogLevel, "new", new.LogLevel)
	}
}

// Stop stops watching for config changes
func (m *Manager) Stop() {
	close(m.stopCh)
	m.watcher.Close()
}
