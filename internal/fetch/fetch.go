// Package fetch downloads public web pages for a planner, which has no network of its own.
//
// It is plain code outside the sandbox. It only reads: no forms, no cookies, no logins, and never an
// address on this computer or its network.
package fetch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"strings"
	"syscall"
	"time"
)

const (
	Most    = 10       // pages in one round
	maxPage = 5 << 20  // bytes
	maxAll  = 25 << 20 // bytes in one round
	maxLink = 2000     // links taken from one page
	Folder  = "research"
	agent   = "perpetual/1 (automated, downloads single pages)"
)

// Page is one address that was asked for, and what came of it.
type Page struct {
	URL   string `json:"url"`
	File  string `json:"file,omitempty"` // where it is in the project
	Bytes int    `json:"bytes,omitempty"`
	Why   string `json:"why,omitempty"` // why there is no file
	Body  []byte `json:"-"`
}

type Fetcher struct {
	Pause  time.Duration                // between two requests
	reach  func(ip netip.AddrPort) bool // nil means public addresses only
	client *http.Client
}

var errPrivate = errors.New("this address is not on the public internet")

func New() *Fetcher {
	f := &Fetcher{Pause: time.Second}
	dial := &net.Dialer{Timeout: 10 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		// Here the name is already looked up, so a name that points at this network does not get past.
		ip, err := netip.ParseAddrPort(address)
		if err != nil {
			return err
		}
		if f.reach != nil && f.reach(ip) || f.reach == nil && public(ip) {
			return nil
		}
		return errPrivate
	}}
	f.client = &http.Client{Transport: &http.Transport{DialContext: dial.DialContext, ForceAttemptHTTP2: true,
		TLSHandshakeTimeout: 10 * time.Second, MaxResponseHeaderBytes: 1 << 16}}
	return f
}

// Ranges that Go does not call private but that are not the public internet either.
var special = func() (out []netip.Prefix) {
	for _, p := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24",
		"203.0.113.0/24", "240.0.0.0/4", "64:ff9b::/96", "64:ff9b:1::/48", "2001::/23", "2001:db8::/32", "2002::/16"} {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}()

func public(a netip.AddrPort) bool {
	ip := a.Addr().Unmap()
	for _, p := range special {
		if p.Contains(ip) {
			return false
		}
	}
	return (a.Port() == 80 || a.Port() == 443) && ip.IsGlobalUnicast() && !ip.IsPrivate()
}

// Allowed says whether an address is on one of the sites. Sites are separated by commas; "*" is any.
func Allowed(sites string, u *url.URL) error {
	if u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return errors.New("only plain web addresses can be downloaded")
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	for _, s := range strings.Split(sites, ",") {
		s = strings.ToLower(strings.TrimSpace(s))
		if s == "*" || s != "" && (host == s || strings.HasSuffix(host, "."+s)) {
			return nil
		}
	}
	return fmt.Errorf("%s is not one of the sites you allowed", host)
}

// Get downloads pages one after the other. A page that fails is reported and does not stop the rest.
func (f *Fetcher) Get(ctx context.Context, sites string, urls []string) []Page {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	client := *f.client
	client.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("it sends us on too many times")
		}
		if err := Allowed(sites, r.URL); err != nil {
			return err
		}
		return f.welcome(ctx, sites, r.URL)
	}
	left, out := maxAll, []Page{}
	names := map[string]bool{}
	for i, address := range urls {
		if i > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(f.Pause):
			}
		}
		p := Page{URL: address}
		body, kind, err := f.one(ctx, &client, sites, address, min(left, maxPage))
		if err != nil {
			var u *url.Error // it repeats the address
			if errors.As(err, &u) {
				err = u.Err
			}
			p.Why = err.Error()
		} else {
			p.File, p.Bytes, p.Body = name(address, kind, names), len(body), body
			left -= len(body)
		}
		out = append(out, p)
	}
	return out
}

func (f *Fetcher) one(ctx context.Context, client *http.Client, sites, address string, most int) (body []byte, kind string, err error) {
	u, err := url.Parse(address)
	if err != nil {
		return nil, "", errors.New("that is not an address")
	}
	if err := Allowed(sites, u); err != nil {
		return nil, "", err
	}
	if err := f.welcome(ctx, sites, u); err != nil {
		return nil, "", err
	}
	res, err := f.ask(ctx, client, u.String())
	if err != nil {
		return nil, "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("the site answered %d", res.StatusCode)
	}
	body, err = io.ReadAll(io.LimitReader(res.Body, int64(most)+1))
	if err == nil && len(body) > most {
		err = errors.New("it is too large")
	}
	return body, res.Header.Get("Content-Type"), err
}

func (f *Fetcher) ask(ctx context.Context, client *http.Client, address string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", address, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", agent)
	return client.Do(req)
}

// welcome asks the site's robots.txt whether programs may read the address.
func (f *Fetcher) welcome(ctx context.Context, sites string, u *url.URL) error {
	client := *f.client
	client.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("it sends us on too many times")
		}
		return Allowed(sites, r.URL)
	}
	res, err := f.ask(ctx, &client, u.Scheme+"://"+u.Host+"/robots.txt")
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode >= 500 {
		return errors.New("the site did not say whether programs are welcome")
	}
	if res.StatusCode != http.StatusOK {
		return nil // it has no rules
	}
	rules, err := io.ReadAll(io.LimitReader(res.Body, 512<<10))
	if err != nil {
		return err
	}
	if !permits(string(rules), u.EscapedPath()+query(u)) {
		return errors.New("the site asks programs not to read this page (robots.txt)")
	}
	return nil
}

func query(u *url.URL) string {
	if u.RawQuery == "" {
		return ""
	}
	return "?" + u.RawQuery
}

// permits reads robots.txt as RFC 9309 says: the group for us, or else the one for everybody, and in
// it the longest rule that matches. If two are as long, the page may be read.
func permits(rules, address string) bool {
	if address == "" || address[0] != '/' {
		address = "/" + address
	}
	type rule struct {
		allow bool
		path  string
	}
	ours, all := []rule{}, []rule{}
	named, forUs, forAll, inRules := false, false, false, true
	for _, line := range strings.Split(rules, "\n") {
		line, _, _ = strings.Cut(line, "#")
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key, value = strings.ToLower(strings.TrimSpace(key)), strings.TrimSpace(value)
		switch key {
		case "user-agent":
			if inRules {
				forUs, forAll, inRules = false, false, false
			}
			if strings.EqualFold(value, "perpetual") {
				forUs, named = true, true
			}
			forAll = forAll || value == "*"
		case "allow", "disallow":
			inRules = true
			if value == "" {
				continue
			}
			r := rule{key == "allow", value}
			if forUs {
				ours = append(ours, r)
			}
			if forAll {
				all = append(all, r)
			}
		}
	}
	if !named {
		ours = all
	}
	may, longest := true, -1
	for _, r := range ours {
		pattern := strings.ReplaceAll(regexp.QuoteMeta(strings.TrimSuffix(r.path, "$")), `\*`, ".*")
		if strings.HasSuffix(r.path, "$") {
			pattern += "$"
		}
		re, err := regexp.Compile("^" + pattern)
		if err != nil || !re.MatchString(address) {
			continue
		}
		if n := len(r.path); n > longest || n == longest && r.allow {
			may, longest = r.allow, n
		}
	}
	return may
}

var odd = regexp.MustCompile(`[^a-z0-9]+`)

// name makes a short file name that no other page has.
func name(address, kind string, taken map[string]bool) string {
	u, _ := url.Parse(address)
	base := strings.Trim(odd.ReplaceAllString(strings.ToLower(u.Hostname()+" "+strings.TrimSuffix(u.Path, path.Ext(u.Path))), "-"), "-")
	base = strings.TrimRight(base[:min(len(base), 80)], "-")
	kind, _, _ = mime.ParseMediaType(kind)
	ext := map[string]string{"text/html": ".html", "application/xhtml+xml": ".html", "application/json": ".json", "text/css": ".css",
		"text/javascript": ".js", "application/javascript": ".js", "text/xml": ".xml", "application/xml": ".xml", "application/rss+xml": ".xml",
		"application/atom+xml": ".xml", "text/csv": ".csv", "text/markdown": ".md", "application/pdf": ".pdf", "image/svg+xml": ".svg",
		"image/png": ".png", "image/jpeg": ".jpg", "image/gif": ".gif", "image/webp": ".webp", "text/plain": ".txt"}[kind]
	if ext == "" {
		ext = ".bin"
	}
	out := base + ext
	for n := 2; taken[out]; n++ {
		out = fmt.Sprintf("%s-%d%s", base, n, ext)
	}
	taken[out] = true
	return Folder + "/" + out
}

var (
	attribute = regexp.MustCompile(`(?i)\b(?:href|src)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>]+))`)
	written   = regexp.MustCompile(`https?://[^\s"'<>\\)\]}]+`)
)

// Links lists the addresses in a page, or in any other text if from is "".
func Links(from string, text []byte) map[string]bool {
	out := map[string]bool{}
	base, err := url.Parse(from)
	if err != nil {
		return out
	}
	add := func(raw []byte) {
		if len(raw) == 0 || len(out) >= maxLink {
			return
		}
		u, err := base.Parse(strings.ReplaceAll(string(bytes.TrimSpace(raw)), "&amp;", "&"))
		if err == nil && (u.Scheme == "http" || u.Scheme == "https") {
			out[Plain(u.String())] = true
		}
	}
	for _, m := range attribute.FindAllSubmatch(text, 2*maxLink) {
		add(bytes.Join(m[1:], nil))
	}
	for _, m := range written.FindAll(text, 2*maxLink) {
		add(bytes.TrimRight(m, ".,;:!?"))
	}
	return out
}

// Plain is an address without its #part, which is never sent, so that two that mean the same are the same.
func Plain(address string) string {
	address, _, _ = strings.Cut(address, "#")
	u, err := url.Parse(address)
	if err != nil {
		return address
	}
	u.Host, u.Scheme = strings.ToLower(u.Host), strings.ToLower(u.Scheme)
	if u.Path == "" {
		u.Path = "/"
	}
	return u.String()
}
