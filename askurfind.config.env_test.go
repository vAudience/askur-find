// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExpandEnv(t *testing.T) {
	t.Setenv("ASKUR_FIND_T_SET", "value")
	t.Setenv("ASKUR_FIND_T_EMPTY", "")
	for in, want := range map[string]string{
		"a: ${ASKUR_FIND_T_SET}":                                       "a: value",
		"a: ${ASKUR_FIND_T_EMPTY}":                                     "a: ",
		"a: ${ASKUR_FIND_T_EMPTY:-fall:back}":                          "a: fall:back",
		"a: ${ASKUR_FIND_T_SET:-unused}":                               "a: value",
		"a: ${ASKUR_FIND_T_SET:!required}":                             "a: value",
		"a: ${ASKUR_FIND_T_EMPTY:-x:!required}":                        "a: x:!required",
		"a: ${ASKUR_FIND_T_SET} ${ASKUR_FIND_T_SET}\nb: $ASKUR_FIND_X": "a: value value\nb: $ASKUR_FIND_X",
	} {
		got, err := expandEnv(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	_, err := expandEnv("a: ${ASKUR_FIND_T_EMPTY:!required}\nb: ${ASKUR_FIND_T_GONE:!required} ${ASKUR_FIND_T_GONE:!required} ${ASKUR_FIND_T_SET}")
	require.Error(t, err)
	assert.EqualError(t, err, "missing required environment variables: ASKUR_FIND_T_EMPTY, ASKUR_FIND_T_GONE")
}

// The folder's config cannot read the caller's environment.
func TestOnlyOwnVariablesAreFilledIn(t *testing.T) {
	t.Setenv("SOME_TOKEN", "hush-hush")
	t.Setenv("ASKUR_FIND_T_KEY", "value")
	for _, model := range []string{"${SOME_TOKEN}", "${SOME_TOKEN:-x}", "${SOME_TOKEN:!required}", "x${ASKUR_FIND_T_KEY}${SOME_TOKEN}", "${ASKUR_FIND_/../SOME_TOKEN}"} {
		dir := t.TempDir()
		writeConfig(t, dir, strings.Replace(configWithoutKey, `"test-model"`, `"`+model+`"`, 1))
		_, err := LoadConfig(dir)
		require.Error(t, err, model)
		assert.Contains(t, err.Error(), "only names that begin with ASKUR_FIND_", model)
		assert.NotContains(t, err.Error(), "hush-hush", model)
	}
}

var configWithoutKey = strings.Replace(validConfigTmpl, `  api_key: "${ASKUR_FIND_TEST_KEY:!required}"`+"\n", "", 1)

func TestVariablesInTheParsedFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ASKUR_FIND_T_DIM", "256")
	t.Setenv("ASKUR_FIND_T_MODEL", "a\"\nversion: 7 # \\")
	writeConfig(t, dir, "# ${ASKUR_FIND_T_GONE:!required} and ${HOME} in a comment\n"+strings.NewReplacer(
		"dimensions: 1024", "dimensions: ${ASKUR_FIND_T_DIM} # ${HOME}", `"test-model"`, `"${ASKUR_FIND_T_MODEL}"`).Replace(configWithoutKey))
	cfg, err := LoadConfig(dir)
	require.NoError(t, err)
	assert.Equal(t, 256, cfg.Embedding.Dimensions)
	assert.Equal(t, os.Getenv("ASKUR_FIND_T_MODEL"), cfg.Embedding.Model, "a value cannot add keys")
	assert.Equal(t, 1, cfg.Version)
}

func TestNoVariablesInTheServerAddress(t *testing.T) {
	t.Setenv("ASKUR_FIND_T_KEY", "hush-hush")
	for _, base := range []string{`"http://127.0.0.1:1/${ASKUR_FIND_T_KEY}"`, `"http://127.0.0.1:1/${ASKUR_FIND_T_GONE:-x}"`, "*a"} {
		dir := t.TempDir()
		writeConfig(t, dir, strings.NewReplacer(`"http://127.0.0.1:8000/v1"`, base,
			"version: 1", "version: 1\nx: &a \"http://127.0.0.1:1/${ASKUR_FIND_T_KEY}\"").Replace(configWithoutKey))
		_, err := LoadConfig(dir)
		require.Error(t, err, base)
		assert.Contains(t, err.Error(), "embedding.base_url", base)
		assert.NotContains(t, err.Error(), "hush-hush", base)
	}
}

// Text goes to another machine only if somebody outside the folder agreed.
func TestServerNeedsConsent(t *testing.T) {
	for _, c := range []struct {
		base, allow string
		ok          bool
	}{
		// This machine, and what only looks like it.
		{"http://127.0.0.1:8000/v1", "", true},
		{"http://127.9.9.9/v1", "", true},
		{"http://[::1]:8000/v1", "", true},
		{"http://LOCALHOST:8000/v1", "", true},
		{"http://localhost.example.com/v1", "", false},
		{"http://127.0.0.1.example.com/v1", "", false},
		{"http://localhost" + "@api.example.com/v1", "", false},
		{"http://127.0.0.1:8000" + "@api.example.com/v1", "http://api.example.com", false},
		{"http://0.0.0.0:8000/v1", "", false},
		{"http://203.0.113.7:8000/v1", "", false},
		// A bare host is https on port 443.
		{"https://api.example.com/v1", "", false},
		{"https://api.example.com/v1", "example.com", false},
		{"https://api.example.com/v1", "other.org, API.example.com", true},
		{"https://api.example.com:443/v1", "api.example.com", true},
		{"http://api.example.com/v1", "api.example.com", false},
		{"http://api.example.com:443/v1", "api.example.com", false},
		{"https://api.example.com:8443/v1", "api.example.com", false},
		// Another port has to be named, and is https too.
		{"https://api.example.com/v1", "api.example.com:443", true},
		{"https://api.example.com:8443/v1", "api.example.com:8443", true},
		{"https://api.example.com:8443/v1", "https://api.example.com:8443", true},
		{"https://api.example.com:8443/v1", "api.example.com:443", false},
		{"http://203.0.113.7:8000/v1", "203.0.113.7:8000", false},
		// In clear only when the entry says so, and then nothing else.
		{"http://203.0.113.7:8000/v1", "http://203.0.113.7:8000", true},
		{"http://203.0.113.7:8001/v1", "http://203.0.113.7:8000", false},
		{"http://203.0.113.7:8000/v1", "http://203.0.113.7", false},
		{"https://203.0.113.7:8000/v1", "http://203.0.113.7:8000", false},
		{"https://[fd00::7]/v1", "fd00::7", true},
		{"https://[fd00::7]/v1", "[fd00:0::7]", true},
		{"https://[fd00::7]:8000/v1", "[fd00::7]:8000", true},
		{"https://[fd00::7]:8000/v1", "[fd00::7]", false},
		// An entry that cannot be used is an error, also beside a good one.
		{"https://api.example.com/v1", "https://api.example.com/v1, api.example.com", false},
		{"https://api.example.com/v1", "ftp://api.example.com", false},
		{"file:///etc/passwd", "", false},
	} {
		t.Run(c.base+" allowed "+c.allow, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv(EnvAllowHosts, c.allow)
			writeConfig(t, dir, strings.Replace(configWithoutKey, "http://127.0.0.1:8000/v1", c.base, 1))
			col, err := Open(dir)
			if c.ok {
				require.NoError(t, err)
				require.NoError(t, col.Close())
				return
			}
			require.Error(t, err)
			assert.NoFileExists(t, filepath.Join(dir, indexDBFilename), "refused before anything is made")
		})
	}
	_, err := embedderFromConfig(EmbeddingConfig{Provider: "local"})
	assert.ErrorContains(t, err, "base_url is missing")
}

// A server cannot send text and key on: not to another host, not to another port,
// not from https to http.
func TestRedirectsAreNotFollowed(t *testing.T) {
	var reached int
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached++ }))
	defer other.Close()
	otherTLS := httptest.NewTLSServer(other.Config.Handler)
	defer otherTLS.Close()
	for name, to := range map[string]string{
		"port": otherTLS.URL, "host": strings.Replace(otherTLS.URL, "127.0.0.1", "localhost", 1), "http": other.URL,
	} {
		for _, code := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
			first := 0
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				first++
				http.Redirect(w, r, to, code)
			}))
			e := NewEmbedder(EmbeddingConfig{Provider: "local", Model: "m", Dimensions: 8, BaseURL: srv.URL, APIKey: "k"}).(*openAIEmbedder)
			// Any certificate would do: a refused one must not pass for a refused redirect.
			trusting := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}} // #nosec G402 -- a test server.
			e.httpClient.Transport, e.probeClient.Transport = trusting, trusting
			_, err := e.EmbedQuery(context.Background(), "q")
			assert.ErrorContains(t, err, "status 3", name)
			assert.Error(t, e.Probe(context.Background()), name)
			assert.Equal(t, 2, first, name)
			srv.Close()
		}
	}
	assert.Zero(t, reached)
}

func TestServerAnswersAreBounded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for range embedMaxResponse>>20 + 8 {
			if _, err := w.Write(make([]byte, 1<<20)); err != nil {
				return
			}
		}
	}))
	defer srv.Close()
	_, err := newTestEmbedder(srv.URL, 8).EmbedQuery(context.Background(), "q")
	assert.ErrorContains(t, err, "more than")
}

// The message gives the entry that would allow exactly this server.
func TestRefusalNamesTheEntry(t *testing.T) {
	for base, entry := range map[string]string{
		"https://api.example.com/v1":      "api.example.com",
		"https://api.example.com:8443/v1": "api.example.com:8443",
		"http://203.0.113.7:8000/v1":      "http://203.0.113.7:8000",
		"https://[fd00::7]:8000":          "[fd00::7]:8000",
	} {
		t.Setenv(EnvAllowHosts, "")
		_, err := checkServer(base)
		require.ErrorContains(t, err, EnvAllowHosts+"="+entry)
		t.Setenv(EnvAllowHosts, entry)
		_, err = checkServer(base)
		assert.NoError(t, err)
	}
}

// The server that is checked is the one that is used: every host has one
// spelling, and what has several readings is refused, in the folder's address and
// in the entry from outside. want is the host of the requests, "" a refusal.
func TestOneReadingOfAHost(t *testing.T) {
	for _, c := range []struct{ host, entry, want string }{
		// Letters that Unicode folds to ASCII ones, and others.
		{"ap\u0130.example.com", "api.example.com", ""},
		{"ap\u0130.example.com", "ap\u0130.example.com", ""},
		{"\u212A.example.com", "k.example.com", ""},
		{"k.example.com", "\u212A.example.com", ""},
		{"b\u00fccher.example.com", "b\u00fccher.example.com", ""},
		{"XN--bcher-kva.example.com", "xn--bcher-kva.example.com", "xn--bcher-kva.example.com"},
		{"loca\u017fhost", "", ""},
		{"API.example.COM", "api.EXAMPLE.com", "api.example.com"},
		// A trailing dot is another name to TLS and the same one to DNS.
		{"api.example.com.", "api.example.com", ""},
		{"api.example.com", "api.example.com.", ""},
		{"localhost.", "", ""},
		{"api..example.com", "api..example.com", ""},
		// Escapes.
		{"api%2eexample.com", "api.example.com", ""},
		{"ap%69.example.com", "api.example.com", ""},
		{"%e2%84%aa.example.com", "k.example.com", ""},
		{"api.example.com", "ap%69.example.com", ""},
		// IPv6: one spelling, no zone.
		{"[::1]", "", "[::1]"},
		{"[0:0:0:0:0:0:0:1]", "", "[::1]"},
		{"[::1%25lo]", "", ""},
		{"[fe80::1%25eth0]", "[fe80::1%25eth0]", ""},
		{"[FD00:0::7]", "fd00::7", "[fd00::7]"},
		{"[::ffff:127.0.0.1]", "", "127.0.0.1"},
		{"[::ffff:203.0.113.7]", "203.0.113.7", "203.0.113.7"},
		// Numbers that a resolver may take for an address.
		{"127.1", "127.1", ""},
		{"0x7f000001", "0x7f000001", ""},
		{"0x7f.0.0.1", "0x7f.0.0.1", ""},
		{"2130706433", "2130706433", ""},
		{"0177.0.0.1", "0177.0.0.1", ""},
		{"127.0.0.01", "127.0.0.01", ""},
		// Ends of the host.
		{"api.example.com\\@other.example.org", "api.example.com", ""},
		{"api.example.com:0443", "api.example.com", "api.example.com"},
		{"api.example.com:", "api.example.com", "api.example.com"},
		{"api.example.com:0", "api.example.com:0", ""},
		{"api.example.com:70000", "api.example.com:70000", ""},
		{"api.example.com?x=", "api.example.com", ""},
	} {
		t.Run(c.host+" allowed "+c.entry, func(t *testing.T) {
			t.Setenv(EnvAllowHosts, c.entry)
			e, err := embedderFromConfig(EmbeddingConfig{Provider: "local", BaseURL: "https://" + c.host + "/v1"})
			if c.want == "" {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			req, err := http.NewRequest(http.MethodPost, e.(*openAIEmbedder).endpoint, nil)
			require.NoError(t, err)
			assert.Equal(t, c.want, req.URL.Host)
			assert.Equal(t, "/v1/embeddings", req.URL.Path)
		})
	}
	t.Setenv(EnvAllowHosts, "")
	_, err := checkServer("https://b\u00fccher.example.com/v1")
	assert.ErrorContains(t, err, "xn--")
}
