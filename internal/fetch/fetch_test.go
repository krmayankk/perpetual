package fetch

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
)

// site is a web site on this machine that the fetcher is told it may reach.
func site(t *testing.T, robots string, pages http.HandlerFunc) (*Fetcher, string, *[]string) {
	t.Helper()
	seen := &[]string{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			if robots == "" {
				w.WriteHeader(404)
			}
			fmt.Fprint(w, robots)
			return
		}
		*seen = append(*seen, r.Method+" "+r.URL.String())
		if len(r.Cookies()) > 0 || r.Header.Get("Authorization") != "" {
			t.Error("it sent something about us")
		}
		pages(w, r)
	}))
	t.Cleanup(s.Close)
	f := New()
	f.Pause = 0
	own := netip.MustParseAddrPort(s.Listener.Addr().String())
	f.reach = func(a netip.AddrPort) bool { return a == own }
	return f, s.URL, seen
}

func TestPagesAreSavedAndProblemsExplained(t *testing.T) {
	f, at, seen := site(t, "User-agent: *\nDisallow: /private\nAllow: /private/but-this$", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "id", Value: "x"})
		switch r.URL.Path {
		case "/big":
			w.Write(make([]byte, maxPage+1))
		case "/away":
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data", 302)
		case "/sneaky":
			http.Redirect(w, r, "/private/x", 302)
		case "/loop":
			http.Redirect(w, r, "/loop", 302)
		case "/gone":
			w.WriteHeader(404)
		default:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, "hello ", r.URL)
		}
	})
	want := []struct{ url, file, why string }{
		{at + "/a/b.html", "research/127-0-0-1-a-b.html", ""},
		{at + "/a/b.html?page=2", "research/127-0-0-1-a-b-2.html", ""},
		{at + "/private/x", "", "robots.txt"},
		{at + "/private/but-this", "research/127-0-0-1-private-but-this.html", ""},
		{at + "/big", "", "too large"},
		{at + "/away", "", "not on the public internet"},
		{at + "/sneaky", "", "robots.txt"},
		{at + "/loop", "", "too many times"},
		{at + "/gone", "", "404"},
		{"file:///etc/passwd", "", "plain web addresses"},
		{"http://me:secret@example.com/", "", "plain web addresses"},
	}
	var urls []string
	for _, w := range want {
		urls = append(urls, w.url)
	}
	for i, p := range f.Get(context.Background(), "*", urls) {
		if p.File != want[i].file || !strings.Contains(p.Why, want[i].why) || (p.Why == "") != (p.File != "") {
			t.Errorf("%s: %q %q", p.URL, p.File, p.Why)
		}
	}
	for _, s := range *seen {
		if strings.Contains(s, "/private/x") || !strings.HasPrefix(s, "GET ") {
			t.Errorf("asked for %s", s)
		}
	}
}

func TestOnlyThePublicInternetIsReached(t *testing.T) {
	for a, want := range map[string]bool{"93.184.215.14:443": true, "[2606:2800:21f:cb07:6820:80da:af6b:8b2c]:80": true, "93.184.215.14:22": false,
		"127.0.0.1:80": false, "10.0.0.1:443": false, "192.168.1.1:80": false, "172.17.0.1:80": false, "169.254.169.254:80": false, "100.64.0.1:80": false,
		"0.0.0.0:80": false, "224.0.0.1:80": false, "255.255.255.255:80": false, "[::1]:80": false, "[::]:80": false, "[fe80::1]:80": false,
		"[fd00::1]:80": false, "[::ffff:127.0.0.1]:80": false, "[::ffff:10.0.0.1]:443": false, "[64:ff9b::7f00:1]:80": false, "[2002:7f00:1::]:80": false} {
		if public(netip.MustParseAddrPort(a)) != want {
			t.Errorf("%s: want %v", a, want)
		}
	}
	s := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("it reached this computer") }))
	defer s.Close()
	at := strings.Replace(s.URL, "127.0.0.1", "localhost", 1) // a name, so only the check after looking it up can stop it
	if p := New().Get(context.Background(), "*", []string{at}); p[0].Why == "" {
		t.Error("nothing stopped it")
	}
}

func TestSitesYouAllowed(t *testing.T) {
	for _, c := range []struct {
		sites, url string
		ok         bool
	}{{"*", "https://a.com/x", true}, {"a.com, b.org", "https://www.B.org/", true}, {"a.com", "https://nota.com/", false},
		{"a.com", "https://a.com.evil.net/", false}, {"", "https://a.com/", false}, {"*", "ftp://a.com/", false}} {
		u, _ := url.Parse(c.url)
		if (Allowed(c.sites, u) == nil) != c.ok {
			t.Errorf("%q %s: want %v", c.sites, c.url, c.ok)
		}
	}
}

func TestRobots(t *testing.T) {
	const r = "User-agent: other\nDisallow: /\n\nUser-agent: a\nUser-agent: *\nDisallow: /x # not this\nDisallow: /*.pdf$\nAllow: /x/y\nDisallow:\n"
	for path, want := range map[string]bool{"/": true, "/x": false, "/x/z": false, "/x/y/1": true, "/a.pdf": false, "/a.pdf?b": true} {
		if permits(r, path) != want {
			t.Errorf("%s: want %v", path, want)
		}
	}
	if permits(r+"\nUser-agent: Perpetual\nDisallow: /\n", "/") {
		t.Error("the group for us was not used")
	}
}

func TestLinks(t *testing.T) {
	got := Links("https://a.com/dir/p.html", []byte(`<a href="q.html#top">1</a><a HREF='/r?a=1&amp;b=2'>2</a><script src=//cdn.net/x.js></script>
		see https://b.org/z. <a href="mailto:x@y.z">3</a><a href="javascript:x()">4</a>`))
	for _, want := range []string{"https://a.com/dir/q.html", "https://a.com/r?a=1&b=2", "https://cdn.net/x.js", "https://b.org/z"} {
		if !got[want] {
			t.Errorf("%s is missing from %v", want, got)
		}
	}
	if len(got) != 4 || Plain("HTTPS://A.com#x") != "https://a.com/" {
		t.Errorf("%v", got)
	}
}
