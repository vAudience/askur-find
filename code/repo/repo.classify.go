// SPDX-License-Identifier: AGPL-3.0-only

package repo

import (
	"bytes"
	"path"
	"regexp"
	"slices"
	"strings"
)

// Languages. An empty language means "text": searchable, not parsed.
const (
	LangGo         = "go"
	LangTypeScript = "typescript"
	LangPython     = "python"
	LangMarkdown   = "markdown"
	LangText       = ""
)

var langByExt = map[string]string{
	".go": LangGo,
	".ts": LangTypeScript, ".tsx": LangTypeScript, ".mts": LangTypeScript, ".cts": LangTypeScript,
	".py": LangPython, ".pyi": LangPython,
	".md": LangMarkdown, ".markdown": LangMarkdown,
}

// Lang returns the language of a path, judged by its extension.
func Lang(p string) string { return langByExt[strings.ToLower(path.Ext(p))] }

var (
	secretExts  = map[string]bool{".pem": true, ".key": true, ".p12": true, ".pfx": true, ".jks": true, ".keystore": true, ".kdbx": true, ".env": true, ".tfstate": true, ".tfvars": true}
	secretNames = map[string]bool{
		".env": true, ".envrc": true, ".netrc": true, "_netrc": true, ".npmrc": true, ".yarnrc.yml": true, ".pypirc": true,
		".htpasswd": true, ".creds": true, ".git-credentials": true, ".dockercfg": true, ".vault-token": true,
		".pgpass": true, ".my.cnf": true, ".s3cfg": true, ".renviron": true, "kubeconfig": true, "auth.json": true,
	}
	// words that mark a data file (not source code, not a note) as holding secrets.
	secretWords    = []string{"secret", "credential", "service-account", "service_account", "serviceaccount"}
	secretDataExts = map[string]bool{"": true, ".json": true, ".yaml": true, ".yml": true, ".toml": true, ".ini": true, ".txt": true, ".env": true, ".properties": true, ".xml": true, ".csv": true, ".cfg": true, ".conf": true}
	// endings a copy of a file gets; the file under them decides.
	backupSuffixes = []string{"~", ".bak", ".old", ".orig", ".dec", ".enc", ".swp", ".backup", ".save"}
	envNames       = map[string]bool{"env.local": true, "env.production": true, "env.prod": true, "env.development": true, "env.dev": true, "env.staging": true, "env.test": true}
	secretFiles    = []string{".docker/config.json", ".kube/config"}
	secretDirs     = []string{".aws", ".ssh", ".gnupg"}
	privateKeyRe   = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY( BLOCK)?-----(\r?\n|(\\r)?\\n[A-Za-z0-9+/]{16})`)
)

// SecretName reports whether a file usually holds secrets. Such a file is
// listed by name; its content is never indexed, searched or shown.
func SecretName(p string) bool {
	low := strings.ToLower(p)
	base := path.Base(low)
	for _, s := range []string{".example", ".sample", ".template", ".pub"} {
		if strings.HasSuffix(base, s) {
			return false
		}
	}
	for trimmed := true; trimmed; {
		trimmed = false
		for _, s := range backupSuffixes {
			if rest, ok := strings.CutSuffix(base, s); ok && rest != "" {
				base, trimmed = rest, true
			}
		}
	}
	ext := path.Ext(base)
	for _, f := range secretFiles {
		if low == f || strings.HasSuffix(low, "/"+f) {
			return true
		}
	}
	for _, d := range strings.Split(path.Dir(low), "/") {
		if slices.Contains(secretDirs, d) {
			return true
		}
	}
	switch {
	case secretNames[base] || secretExts[ext] || envNames[base]:
		return true
	case strings.HasPrefix(base, ".env.") || strings.HasPrefix(base, ".env_") || strings.HasPrefix(base, ".env-"):
		return true
	case strings.HasSuffix(base, ".env.local") || strings.Contains(base, ".dev.vars") || strings.HasPrefix(base, ".dev.vars"):
		return true
	case strings.HasPrefix(base, "id_rsa") || strings.HasPrefix(base, "id_dsa") || strings.HasPrefix(base, "id_ecdsa") || strings.HasPrefix(base, "id_ed25519"):
		return Lang(base) == LangText
	}
	if !secretDataExts[ext] {
		return false
	}
	for _, w := range secretWords {
		if strings.Contains(base, w) {
			return true
		}
	}
	return false
}

// HoldsKey says whether content carries a private key, as a block of its own
// or inside a string (as in a cloud account's key file).
func HoldsKey(content []byte) bool {
	return bytes.Contains(content, []byte("PRIVATE KEY")) && privateKeyRe.Match(content)
}
