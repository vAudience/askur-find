// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/vAudience/askur-find/internal/names"
)

// EnvAllowHosts is the environment variable that names the servers, other than
// this machine, that Open may send the text of memos and queries to, separated by
// commas. An entry is host (https on port 443), host:port (https on that port), or
// http://host[:port], the only form that allows sending in clear.
const EnvAllowHosts = names.AllowHostsEnv

// server is what a yes covers: with the host alone, the folder could choose to
// send text and key in clear, or to another service on that host.
type server struct{ scheme, host, port string }

var defaultPorts = map[string]string{"http": "80", "https": "443"}

// entry is how the server is named in EnvAllowHosts, in its shortest form.
func (s server) entry() string {
	host := s.host
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if s.port != defaultPorts[s.scheme] {
		host += ":" + s.port
	}
	if s.scheme == "http" {
		return "http://" + host
	}
	return host
}

// address is where requests to the server go. It is built from what was checked,
// so that no other reading of the same text can lead somewhere else.
func (s server) address() string {
	if s.scheme == "http" {
		return s.entry()
	}
	return s.scheme + "://" + s.entry()
}

var (
	hostNameRe = regexp.MustCompile(`^[a-z0-9_-]+(\.[a-z0-9_-]+)*$`)
	// A name that ends in a number: resolvers take 127.1 or 0x7f000001 for an
	// address, each in its own way.
	hostNumberRe = regexp.MustCompile(`(^|\.)([0-9]+|0x[0-9a-f]*)$`)
)

// hostOf returns the one spelling of a host, or says what is wrong with it.
func hostOf(host string) (string, error) {
	for i := range len(host) {
		if host[i] >= utf8.RuneSelf {
			return "", errors.New("its host has letters beyond ASCII; write it in its xn-- form")
		}
	}
	host = strings.ToLower(host) // only ASCII is left
	if ip := net.ParseIP(host); ip != nil {
		return ip.String(), nil
	}
	switch {
	case host == "":
		return "", errors.New("it has no host")
	case strings.HasSuffix(host, "."):
		return "", errors.New("its host ends in a dot; write it without")
	case hostNumberRe.MatchString(host):
		return "", errors.New("its host is a number; write an IPv4 address as four decimal numbers")
	case !hostNameRe.MatchString(host):
		return "", errors.New("its host is not a plain name or address")
	}
	return host, nil
}

// serverOf reads an address and splits it into the server and the path. A user
// name in it is refused: it makes one host look like another.
func serverOf(address string) (s server, path string, err error) {
	authority := address
	if _, rest, ok := strings.Cut(address, "://"); ok {
		authority = rest
	}
	if i := strings.IndexAny(authority, `/?#\`); i >= 0 {
		authority = authority[:i]
	}
	// An escaped host, or the zone of an IPv6 address.
	if strings.Contains(authority, "%") {
		return s, "", errors.New("its host holds a %; write it as it is, without a zone")
	}
	u, err := url.Parse(address)
	if err != nil {
		return s, "", errors.New("it is not a valid address") // err quotes it, with a password in it
	}
	switch {
	case defaultPorts[u.Scheme] == "":
		return s, "", errors.New("it is not an http or https address")
	case u.User != nil:
		return s, "", errors.New("it holds a user name")
	case u.RawQuery != "" || u.ForceQuery || u.Fragment != "":
		return s, "", errors.New("it holds a ? or #")
	}
	s = server{scheme: u.Scheme, port: defaultPorts[u.Scheme]}
	if s.host, err = hostOf(u.Hostname()); err != nil {
		return server{}, "", err
	}
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil || n == 0 {
			return server{}, "", errors.New("its port is not a number from 1 to 65535")
		}
		s.port = strconv.FormatUint(n, 10)
	}
	return s, u.EscapedPath(), nil
}

// allowedServer reads one entry of EnvAllowHosts.
func allowedServer(entry string) (server, error) {
	address := entry
	switch {
	case strings.Contains(entry, "://"):
	case strings.Contains(entry, ":") && net.ParseIP(entry) != nil:
		address = "https://[" + entry + "]"
	default:
		address = "https://" + entry
	}
	s, path, err := serverOf(address)
	if err == nil && path != "" {
		err = errors.New("it holds more than a server")
	}
	return s, err
}

// loopback says whether the server is this machine: an address of it, or the one
// name that stands for it, and not a name that only begins like them.
func (s server) loopback() bool {
	ip := net.ParseIP(s.host)
	return s.host == "localhost" || (ip != nil && ip.IsLoopback())
}

// checkServer returns the address to use for baseURL, if text may be sent there.
// The address is in the folder, and the folder may be somebody else's: the consent
// is not.
func checkServer(baseURL string) (string, error) {
	if baseURL == "" {
		return "", errors.New("embedding.base_url is missing")
	}
	target, path, err := serverOf(baseURL)
	if err != nil {
		return "", fmt.Errorf("embedding.base_url: %w", err)
	}
	if target.loopback() {
		return target.address() + path, nil
	}
	for _, entry := range strings.Split(os.Getenv(EnvAllowHosts), ",") {
		if entry = strings.TrimSpace(entry); entry == "" {
			continue
		}
		allowed, err := allowedServer(entry)
		if err != nil {
			return "", fmt.Errorf("an entry of %s cannot be used: %w", EnvAllowHosts, err)
		}
		if allowed == target {
			return target.address() + path, nil
		}
	}
	clear := ""
	if target.scheme == "http" {
		clear = ", in clear,"
	}
	return "", fmt.Errorf("embedding.base_url would send the text of the memos and the key%s to %s port %s, which is not this machine; "+
		"if you want that, set %s=%s", clear, target.host, target.port, EnvAllowHosts, target.entry())
}
