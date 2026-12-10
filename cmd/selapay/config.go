package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
)

// config é o ~/.config/selapay/config.json (permissão 0600): a chave do
// selapay login e o segredo local de cada aplicação e ambiente (D14).
type config struct {
	APIKey string `json:"apiKey,omitempty"`
	// Secrets: "<applicationId>:<ambiente>" → whsec_ local.
	Secrets map[string]string `json:"secrets,omitempty"`
}

func (a *app) configPath() (string, error) {
	dir := a.configDir
	if dir == "" {
		switch {
		case a.getenv("XDG_CONFIG_HOME") != "":
			dir = filepath.Join(a.getenv("XDG_CONFIG_HOME"), "selapay")
		case runtime.GOOS == "windows":
			base, err := os.UserConfigDir()
			if err != nil {
				return "", err
			}
			dir = filepath.Join(base, "selapay")
		default:
			home, err := os.UserHomeDir()
			if err != nil {
				return "", err
			}
			dir = filepath.Join(home, ".config", "selapay")
		}
	}
	return filepath.Join(dir, "config.json"), nil
}

func (a *app) loadConfig() (config, string, error) {
	p, err := a.configPath()
	if err != nil {
		return config{}, "", err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return config{}, p, nil
	}
	if err != nil {
		return config{}, p, err
	}
	var c config
	if err := json.Unmarshal(b, &c); err != nil {
		return config{}, p, errors.New("o arquivo de configuração está corrompido: " + p)
	}
	return c, p, nil
}

// saveConfig grava num temporário 0600 ao lado e renomeia.
func saveConfig(p string, c config) (err error) {
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), "config.*.tmp")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmp.Name())
		}
	}()
	if err = tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err = tmp.Write(append(b, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), p)
}
