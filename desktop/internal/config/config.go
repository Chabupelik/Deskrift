package config

import (
	"encoding/json"
	"os"
	"path/filepath"
)

type Config struct {
	ServerURL string `json:"server_url"`
	PCSecret  string `json:"pc_secret"`
	Quality   string `json:"quality"`
	FPS       int    `json:"fps,omitempty"`
	Autostart bool   `json:"autostart"`
}

func GetConfigPath() string {
	appData := os.Getenv("APPDATA")
	if appData != "" {
		dir := filepath.Join(appData, "Deskrift")
		_ = os.MkdirAll(dir, 0755)
		return filepath.Join(dir, "config.json")
	}
	return "config.json"
}

func Load() *Config {
	cfg := &Config{
		Quality: "high",
	}

	path := GetConfigPath()
	data, err := os.ReadFile(path)
	if err == nil {
		_ = json.Unmarshal(data, cfg)
	}

	cfg.Autostart = IsAutostartEnabled()
	return cfg
}

func (c *Config) Save() error {
	path := GetConfigPath()
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0644)
}
