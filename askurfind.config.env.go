// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

// The config file may refer to environment variables, so that secrets stay out
// of it: ${VAR}, ${VAR:-default} and ${VAR:!required} in a value.
//
// The file may come with a folder that somebody else made. It must not be able to
// read the caller's environment and send it away, so only variables made for this
// tool are filled in, and never in the address of the server.

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/vAudience/askur-find/internal/names"
)

const (
	sepDefault  = ":-"
	sepRequired = ":!"
)

var (
	placeholderRe = regexp.MustCompile(`\$\{([^}]+)\}`)
	ownVariableRe = regexp.MustCompile(`^` + names.EnvPrefix + `[A-Za-z0-9_]+$`)
)

// expandEnv fills the placeholders in. A required variable that is unset or
// empty is an error that names every such variable, and no value.
func expandEnv(input string) (string, error) {
	var out strings.Builder
	var missing []string
	last := 0
	for _, loc := range placeholderRe.FindAllStringSubmatchIndex(input, -1) {
		name, fallback, required := parsePlaceholder(input[loc[2]:loc[3]])
		if !ownVariableRe.MatchString(name) {
			return "", fmt.Errorf("variable %q is not filled in: only names that begin with %s are", name, names.EnvPrefix)
		}
		value := os.Getenv(name)
		if value == "" {
			value = fallback
			if required && !slices.Contains(missing, name) {
				missing = append(missing, name)
			}
		}
		out.WriteString(input[last:loc[0]])
		out.WriteString(value)
		last = loc[1]
	}
	out.WriteString(input[last:])
	if len(missing) > 0 {
		return "", fmt.Errorf("missing required environment variables: %s", strings.Join(missing, ", "))
	}
	return out.String(), nil
}

// parsePlaceholder splits what stands between the braces; the separator that
// comes first decides.
func parsePlaceholder(inner string) (name, fallback string, required bool) {
	d, r := strings.Index(inner, sepDefault), strings.Index(inner, sepRequired)
	switch {
	case d >= 0 && (r < 0 || d < r):
		return inner[:d], inner[d+len(sepDefault):], false
	case r >= 0:
		return inner[:r], "", true
	}
	return inner, "", false
}

// expandNode fills the placeholders of every value below n in. It works on the
// parsed file: what a variable holds cannot add keys to it.
func expandNode(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		value, err := expandEnv(n.Value)
		if err != nil {
			return fmt.Errorf("line %d: %w", n.Line, err)
		}
		if value != n.Value && n.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) == 0 {
			n.Tag = "" // a number or a bool again, if it reads like one
		}
		n.Value = value
		return nil
	}
	for i, c := range n.Content {
		if n.Kind == yaml.MappingNode && i%2 == 0 {
			continue // a key
		}
		if err := expandNode(c); err != nil {
			return err
		}
	}
	return nil
}

// serverAddress is the part of the config that says where text is sent.
type serverAddress struct {
	Embedding struct {
		BaseURL string `yaml:"base_url"`
	} `yaml:"embedding"`
}

// loadYAML reads a config file, fills in the environment and decodes it.
func loadYAML(path string, target any) error {
	raw, err := readRegular(path, maxConfigBytes)
	if err != nil {
		return err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return err
	}
	// Compared and not only looked at: a YAML alias can take the address from
	// another value.
	var before, after serverAddress
	if err := doc.Decode(&before); err != nil {
		return err
	}
	if err := expandNode(&doc); err != nil {
		return err
	}
	if err := doc.Decode(&after); err != nil {
		return err
	}
	if before != after {
		return fmt.Errorf("embedding.base_url: variables are not filled in here; write the address itself")
	}
	return doc.Decode(target)
}
