package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"

	botcore "github.com/crossgg/ncmm-bot/core"
	"gopkg.in/yaml.v3"
)

type Config struct {
	AutoNotify         *bool  `yaml:"auto_notify" json:"auto_notify"`
	AppID              string `yaml:"app_id" json:"app_id"`
	ClientSecret       string `yaml:"client_secret" json:"client_secret"`
	AdminOpenID        string `yaml:"admin_openid" json:"admin_openid"`
	ExecTimeoutMinutes int    `yaml:"exec_timeout_minutes" json:"exec_timeout_minutes"`
	LogEnabled         *bool  `yaml:"log_enabled" json:"log_enabled"`
	LogRetentionDays   int    `yaml:"log_retention_days" json:"log_retention_days"`
	Port               int    `yaml:"port" json:"port"`
	Host               string `yaml:"host" json:"host"`
	NCMMHome           string `yaml:"ncmm_home" json:"ncmm_home"`
	NCMMExe            string `yaml:"ncmm_exe" json:"ncmm_exe"`
}

func (c *Config) IsAutoNotify() bool {
	if c.AutoNotify == nil {
		return true
	}
	return *c.AutoNotify
}

func (c *Config) IsLogEnabled() bool {
	if c.LogEnabled == nil {
		return false
	}
	return *c.LogEnabled
}

type ConfigManager struct {
	mu   sync.RWMutex
	path string
	cfg  *Config
}

func NewConfigManager(path string) *ConfigManager {
	return &ConfigManager{path: path}
}

func (cm *ConfigManager) Get() Config {
	cm.mu.RLock()
	defer cm.mu.RUnlock()
	if cm.cfg == nil {
		return Config{}
	}
	return *cm.cfg
}

func (cm *ConfigManager) Load() (*Config, error) {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	defaultAutoNotify := true
	defaultLogEnabled := false
	cfg := &Config{
		AutoNotify:         &defaultAutoNotify,
		ExecTimeoutMinutes: 60,
		LogEnabled:         &defaultLogEnabled,
		LogRetentionDays:   botcore.DefaultLogRetentionDays,
		Port:               5606,
		Host:               "127.0.0.1",
	}

	detectHostEnv(cfg)

	if _, err := os.Stat(cm.path); os.IsNotExist(err) {
		cm.cfg = cfg
		_ = cm.saveLocked(cfg)
		_ = SyncHostNotify(cfg)
		return cfg, nil
	}

	data, err := os.ReadFile(cm.path)
	if err != nil {
		return nil, fmt.Errorf("读取配置文件失败: %w", err)
	}

	if err := yaml.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("解析配置文件失败: %w", err)
	}

	if cfg.AutoNotify == nil {
		cfg.AutoNotify = &defaultAutoNotify
	}
	if cfg.LogEnabled == nil {
		cfg.LogEnabled = &defaultLogEnabled
	}
	if cfg.LogRetentionDays <= 0 {
		cfg.LogRetentionDays = botcore.DefaultLogRetentionDays
	}
	if cfg.ExecTimeoutMinutes <= 0 {
		cfg.ExecTimeoutMinutes = 60
	}
	if cfg.Port <= 0 {
		cfg.Port = 5606
	}
	if cfg.Host == "" {
		cfg.Host = "127.0.0.1"
	}
	if cfg.NCMMHome == "" || cfg.NCMMExe == "" || !botcore.FileExists(cfg.NCMMExe) {
		detectHostEnv(cfg)
	}

	cm.cfg = cfg
	_ = SyncHostNotify(cfg)
	return cfg, nil
}

func (cm *ConfigManager) Save(newCfg *Config) error {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	if newCfg.ExecTimeoutMinutes <= 0 {
		newCfg.ExecTimeoutMinutes = 60
	}
	if newCfg.LogRetentionDays <= 0 {
		newCfg.LogRetentionDays = botcore.DefaultLogRetentionDays
	}
	if newCfg.NCMMHome == "" || newCfg.NCMMExe == "" || !botcore.FileExists(newCfg.NCMMExe) {
		detectHostEnv(newCfg)
	}
	if err := cm.saveLocked(newCfg); err != nil {
		return err
	}
	_ = SyncHostNotify(newCfg)
	return nil
}

func (cm *ConfigManager) saveLocked(newCfg *Config) error {
	if newCfg.AutoNotify == nil {
		defaultAutoNotify := true
		newCfg.AutoNotify = &defaultAutoNotify
	}
	if newCfg.LogEnabled == nil {
		defaultLogEnabled := false
		newCfg.LogEnabled = &defaultLogEnabled
	}
	if newCfg.LogRetentionDays <= 0 {
		newCfg.LogRetentionDays = botcore.DefaultLogRetentionDays
	}
	dir := filepath.Dir(cm.path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("创建配置目录失败: %w", err)
	}

	data, err := yaml.Marshal(newCfg)
	if err != nil {
		return fmt.Errorf("格式化配置失败: %w", err)
	}

	tmpFile := cm.path + ".tmp"
	if err := os.WriteFile(tmpFile, data, 0644); err != nil {
		return fmt.Errorf("写入临时配置失败: %w", err)
	}

	if err := os.Rename(tmpFile, cm.path); err != nil {
		_ = os.Remove(tmpFile)
		return os.WriteFile(cm.path, data, 0644)
	}

	cm.cfg = newCfg
	return nil
}

func detectHostEnv(cfg *Config) {
	if cfg == nil {
		return
	}
	cfg.NCMMHome, cfg.NCMMExe = botcore.DetectHostEnv(cfg.NCMMHome, cfg.NCMMExe)
}

func SyncHostNotify(cfg *Config) error {
	if cfg == nil {
		return nil
	}
	return botcore.SyncHostNotify(cfg.NCMMHome, "qqbot", cfg.Port, cfg.IsAutoNotify())
}

func isWindows() bool {
	return botcore.IsWindows()
}
