// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gitea.dev/modules/json"
)

var (
	envHost   = strings.ToUpper(name) + "_HOST"
	envToken  = strings.ToUpper(name) + "_TOKEN"
	envConfig = strings.ToUpper(name) + "_CONFIG_DIR"
)

type host struct {
	URL   string `json:"url"`
	User  string `json:"user"`
	Token string `json:"token"`
	// set after a browser sign-in, whose tokens last an hour
	Refresh string `json:"refresh_token,omitempty"`
	Expires int64  `json:"expires,omitempty"`
	// set when the token came from the environment rather than the config file
	fromEnv bool
}

type config struct {
	Hosts []*host `json:"hosts"`
}

func configPath() (string, error) {
	dir := os.Getenv(envConfig)
	if dir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			return "", fmt.Errorf("configPath: %w", err)
		}
		dir = filepath.Join(base, name)
	}
	return filepath.Join(dir, "config.json"), nil
}

func loadConfig() (*config, error) {
	path, err := configPath()
	if err != nil {
		return nil, err
	}
	cfg := &config{}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return cfg, nil
	} else if err != nil {
		return nil, fmt.Errorf("loadConfig: %w", err)
	}
	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("loadConfig: %s is not valid JSON: %w", path, err)
	}
	return cfg, nil
}

func (c *config) save() error {
	path, err := configPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("save: %w", err)
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return fmt.Errorf("save: %w", err)
	}
	// CreateTemp makes the file 0600, and the rename never leaves a half-written token
	tmp, err := os.CreateTemp(filepath.Dir(path), ".config-*.json")
	if err != nil {
		return fmt.Errorf("save: %w", err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return fmt.Errorf("save: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("save: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("save: %w", err)
	}
	return nil
}

// updateConfig changes the config file while no other process does
func updateConfig(ctx context.Context, change func(*config) error) error {
	path, err := configPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("updateConfig: %w", err)
	}
	lock := path + ".lock"
	for {
		f, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			f.Close()
			break
		} else if !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("updateConfig: %w", err)
		}
		if st, err := os.Stat(lock); err == nil && time.Since(st.ModTime()) > 2*time.Minute {
			_ = os.Remove(lock) // left behind by a killed process, a refresh times out well before this
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	defer os.Remove(lock)
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if err := change(cfg); err != nil {
		return err
	}
	return cfg.save()
}

func (c *config) find(serverURL string) *host {
	for _, h := range c.Hosts {
		if h.URL == serverURL {
			return h
		}
	}
	return nil
}

// envTokenFor returns the token from the environment if it is meant for this server.
// Without a host variable it is only unambiguous when at most one server is configured.
func (c *config) envTokenFor(serverURL string) string {
	if env := os.Getenv(envHost); env != "" {
		if envURL, err := normalizeURL(env); err != nil || envURL != serverURL {
			return ""
		}
	} else if len(c.Hosts) > 1 {
		return ""
	}
	return os.Getenv(envToken)
}

func (c *config) put(h *host) {
	c.remove(h.URL)
	c.Hosts = append(c.Hosts, h)
}

func (c *config) remove(serverURL string) bool {
	n := len(c.Hosts)
	c.Hosts = slices.DeleteFunc(c.Hosts, func(h *host) bool { return h.URL == serverURL })
	return len(c.Hosts) != n
}

// normalizeURL turns "example.com/git/" into "https://example.com/git"
func normalizeURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", usageErrorf("%q is not a server URL, use one like https://git.example.com", raw)
	}
	u.User, u.RawQuery, u.Fragment = nil, "", ""
	u.Path = strings.TrimSuffix(strings.TrimSuffix(u.Path, "/"), "/api/v1")
	u.RawPath = ""
	u.Host = strings.ToLower(u.Host)
	return strings.TrimSuffix(u.String(), "/"), nil
}
