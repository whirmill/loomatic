package notify

import "testing"

// splitURL against urllib.parse.urlsplit's scheme and hostname (values from Python 3.14), which Config.problems and
// the messages' server host rely on (Go's net/url refuses some of these, e.g. a non-numeric port).
func TestSplitURLIsUrlsplitsSchemeAndHostname(t *testing.T) {
	for _, c := range []struct{ url, scheme, host string }{
		{"http://Example.org/", "http", "example.org"},
		{"https://u:p@H.example:8080/x", "https", "h.example"},
		{"ftp://x", "ftp", "x"},
		{"http://h:abc", "http", "h"},
		{"http://[::1]:80/", "http", "::1"},
		{"HTTP://h", "http", "h"},
		{"//h/x", "", "h"},
		{"http:/x", "http", ""},
		{"  http://h", "http", "h"},
		{"ht\ttp://h", "http", "h"},
		{"http://h%eth0", "http", "h%eth0"},
		{"x", "", ""},
		{"http://@/", "http", ""},
		{"1http://h", "", ""},
	} {
		if scheme, host := splitURL(c.url); scheme != c.scheme || host != c.host {
			t.Errorf("splitURL(%q) = %q, %q; want %q, %q", c.url, scheme, host, c.scheme, c.host)
		}
	}
}
