// SPDX-License-Identifier: AGPL-3.0-only

// Package names holds the name of the tool and what is derived from it: its
// files, directories and variables.
package names

import (
	"os"
	"path/filepath"
)

const (
	// Tool is the name of the tool: command, cache directory, MCP server.
	Tool = "askur-find"
	// ConfigFile is the config file of a memory folder.
	ConfigFile = "." + Tool + ".config"
	// IgnoreFile is the tool's own ignore file.
	IgnoreFile = "." + Tool + "ignore"
	// CacheDirEnv is the variable that says where indexes are kept.
	CacheDirEnv = EnvPrefix + "CACHE_DIR"
	// AllowHostsEnv is the variable that names the hosts memory text may go to.
	AllowHostsEnv = EnvPrefix + "ALLOW_HOSTS"
	// EnvPrefix begins every variable of the tool.
	EnvPrefix = "ASKUR_FIND_"
)

// CacheDir is where the code indexes are: what CacheDirEnv says, else a
// directory in the user's cache.
func CacheDir() (string, error) {
	if d := os.Getenv(CacheDirEnv); d != "" {
		return d, nil
	}
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, Tool, "code"), nil
}
