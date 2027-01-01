package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/net/html/charset"
)

const userAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36"

var (
	allowPrivate = false
	allowHost    = ""
)

var webHTTP = &http.Client{
	Timeout: 20 * time.Second,
	Transport: &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		TLSHandshakeTimeout: 10 * time.Second,
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second, Control: dialControl}).DialContext,
	},
	CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 8 {
			return errors.New("too many redirects")
		}
		if _, err := webURL(r.URL.String()); err != nil {
			return err
		}
		return behindProxy(r)
	},
}

func behindProxy(r *http.Request) error {
	if p, _ := http.ProxyFromEnvironment(r); p == nil && os.Getenv("HTTPS_PROXY") == "" {
		return nil
	}
	return checkNames(r.Context(), r.URL.Host)
}

func dialControl(_, addr string, _ syscall.RawConn) error {
	if allowPrivate || addr == allowHost || os.Getenv("HTTPS_PROXY") != "" {
		return nil
	}
	ap, err := netip.ParseAddrPort(addr)
	if err != nil {
		return err
	}
	if !public(ap.Addr()) {
		return errors.New("addresses on the local network are not allowed")
	}
	return nil
}

func public(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !netip.MustParsePrefix("100.64.0.0/10").Contains(ip)
}

func webURL(s string) (*url.URL, error) {
	s = strings.TrimSpace(s)
	if s != "" && !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("not a valid web address")
	}
	if allowPrivate || u.Host == allowHost {
		return u, nil
	}
	h := strings.ToLower(u.Hostname())
	ip, ipErr := netip.ParseAddr(h)
	if h == "localhost" || strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".local") || (ipErr == nil && !public(ip)) {
		return nil, errors.New("addresses on the local network are not allowed")
	}
	return u, nil
}

type page struct {
	doc *html.Node
	raw string
	url string
}

func fetch(ctx context.Context, method, addr, form string) (*page, error) {
	req, err := http.NewRequestWithContext(ctx, method, addr, strings.NewReader(form))
	if err != nil {
		return nil, err
	}
	if err := behindProxy(req); err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,text/plain;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	if form != "" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	res, err := webHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		return nil, fmt.Errorf("the site answered %s", res.Status)
	}
	ct := strings.ToLower(res.Header.Get("Content-Type"))
	body := io.LimitReader(res.Body, 5<<20)
	if ct != "" && !strings.Contains(ct, "html") {
		if !strings.HasPrefix(ct, "text/") && !strings.Contains(ct, "json") && !strings.Contains(ct, "xml") {
			return nil, fmt.Errorf("this is not a readable page (%s)", ct)
		}
		b, err := io.ReadAll(body)
		return &page{raw: string(b), url: res.Request.URL.String()}, err
	}
	rd, err := charset.NewReader(body, ct)
	if err != nil {
		return nil, err
	}
	doc, err := html.Parse(rd)
	return &page{doc: doc, url: res.Request.URL.String()}, err
}

func render(ctx context.Context, addr string) (*page, error) {
	exe := findBrowser()
	if exe == "" {
		return nil, errors.New("no browser found")
	}
	dir, err := os.MkdirTemp("", "ownui-page-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	proxy, stop, err := guardProxy()
	if err != nil {
		return nil, err
	}
	defer stop()
	cmd := exec.CommandContext(ctx, exe, append([]string{"--headless=new", "--disable-gpu", "--no-first-run", "--disable-extensions", "--mute-audio",
		"--user-agent=" + userAgent, "--user-data-dir=" + dir, "--virtual-time-budget=8000", "--dump-dom",
		"--proxy-server=http://" + proxy, "--proxy-bypass-list=<-loopback>",
		"--webrtc-ip-handling-policy=disable_non_proxied_udp", "--force-webrtc-ip-handling-policy=disable_non_proxied_udp"}, append(extraBrowserArgs(), addr)...)...)
	cmd.WaitDelay = 2 * time.Second
	hide(cmd)
	out, err := cmd.Output()
	if len(out) == 0 {
		return nil, fmt.Errorf("the page did not load: %v", err)
	}
	doc, err := html.Parse(strings.NewReader(string(out)))
	return &page{doc: doc, url: addr}, err
}

func readPage(ctx context.Context, addr string, contextTokens int) (string, error) {
	u, err := webURL(addr)
	if err != nil {
		return "", err
	}
	p, err := fetch(ctx, "GET", u.String(), "")
	text := ""
	if err == nil {
		text = p.text()
	}
	if err != nil && strings.Contains(err.Error(), "local network") {
		return "", err
	}
	if (err != nil && strings.Contains(err.Error(), "answered")) || (err == nil && p.doc != nil && len(text) < 400) {
		if p2, e2 := render(ctx, u.String()); e2 == nil {
			if t2 := p2.text(); len(t2) > len(text) {
				p, text, err = p2, t2, nil
			}
		} else {
			log.Printf("render: %v", e2)
		}
	}
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(text) == "" {
		return "", errors.New("the page has no readable text")
	}
	limit := min(max(contextTokens*3/4, 3000), 24000)
	if r := []rune(text); len(r) > limit {
		text = string(r[:limit]) + "\n[The rest of the page was left out.]"
	}
	return "Page: " + p.title() + "\nAddress: " + p.url + "\n\n" + text, nil
}

func (p *page) title() string {
	if n := find(p.doc, func(n *html.Node) bool { return n.Data == "title" }); n != nil {
		return squash(inner(n))
	}
	return p.url
}

var skipTags = map[string]bool{"script": true, "style": true, "noscript": true, "svg": true, "nav": true, "footer": true, "iframe": true, "form": true, "template": true, "head": true, "button": true, "select": true, "aside": true}
var blockTags = map[string]bool{"p": true, "div": true, "br": true, "li": true, "tr": true, "h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true, "section": true, "article": true, "pre": true, "blockquote": true, "ul": true, "ol": true, "table": true, "dt": true, "dd": true}

func (p *page) text() string {
	if p.doc == nil {
		return p.raw
	}
	root := p.doc
	for _, tag := range []string{"article", "main"} {
		if n := find(p.doc, func(n *html.Node) bool { return n.Data == tag }); n != nil && len(plain(n)) > 1000 {
			root = n
			break
		}
	}
	return plain(root)
}

func plain(root *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		switch n.Type {
		case html.TextNode:
			b.WriteString(strings.NewReplacer("\n", " ", "\t", " ", "\r", " ").Replace(n.Data))
			return
		case html.ElementNode:
			if skipTags[n.Data] {
				return
			}
			if blockTags[n.Data] {
				b.WriteByte('\n')
			}
			if n.Data == "li" {
				b.WriteString("- ")
			}
			if len(n.Data) == 2 && n.Data[0] == 'h' && n.Data[1] <= '6' {
				b.WriteString("## ")
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
		if n.Type == html.ElementNode {
			if n.Data == "td" || n.Data == "th" {
				b.WriteString(" | ")
			} else if blockTags[n.Data] {
				b.WriteByte('\n')
			}
		}
	}
	walk(root)
	var out []string
	for _, l := range strings.Split(b.String(), "\n") {
		if l = squash(l); l != "" && l != "-" && l != "##" {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

func squash(s string) string { return strings.Join(strings.Fields(s), " ") }

func find(n *html.Node, ok func(*html.Node) bool) *html.Node {
	if n == nil {
		return nil
	}
	if n.Type == html.ElementNode && ok(n) {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if f := find(c, ok); f != nil {
			return f
		}
	}
	return nil
}

func findAll(n *html.Node, ok func(*html.Node) bool) (out []*html.Node) {
	if n == nil {
		return nil
	}
	if n.Type == html.ElementNode && ok(n) {
		return []*html.Node{n}
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		out = append(out, findAll(c, ok)...)
	}
	return out
}

func inner(n *html.Node) string {
	if n == nil {
		return ""
	}
	if n.Type == html.TextNode {
		return n.Data
	}
	s := ""
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		s += inner(c)
	}
	return s
}

func attr(n *html.Node, k string) string {
	if n != nil {
		for _, a := range n.Attr {
			if a.Key == k {
				return a.Val
			}
		}
	}
	return ""
}

func class(name string) func(*html.Node) bool {
	return func(n *html.Node) bool { return contains(strings.Fields(attr(n, "class")), name) }
}

type hit struct{ title, url, snippet string }

type engine struct {
	name  string
	get   func(ctx context.Context, q string) (*page, error)
	parse func(*html.Node) []hit
}

var engines = []engine{
	{"DuckDuckGo", func(ctx context.Context, q string) (*page, error) {
		return fetch(ctx, "GET", "https://html.duckduckgo.com/html/?q="+url.QueryEscape(q), "")
	}, parseDDG},
	{"DuckDuckGo in browser", func(ctx context.Context, q string) (*page, error) {
		return render(ctx, "https://html.duckduckgo.com/html/?q="+url.QueryEscape(q))
	}, parseDDG},
	{"Bing in browser", func(ctx context.Context, q string) (*page, error) {
		return render(ctx, "https://www.bing.com/search?q="+url.QueryEscape(q))
	}, parseBing},
	{"Bing", func(ctx context.Context, q string) (*page, error) {
		return fetch(ctx, "GET", "https://www.bing.com/search?q="+url.QueryEscape(q), "")
	}, parseBing},
	{"Mojeek", func(ctx context.Context, q string) (*page, error) {
		return fetch(ctx, "GET", "https://www.mojeek.com/search?q="+url.QueryEscape(q), "")
	}, parseMojeek},
}

func relevant(q string, hits []hit) bool {
	n := 0
	for _, h := range hits {
		all := strings.ToLower(h.title + " " + h.snippet + " " + h.url)
		for _, w := range strings.Fields(strings.ToLower(q)) {
			if w = strings.Trim(w, `"'?!.,:()`); len([]rune(w)) > 2 && strings.Contains(all, w) {
				n++
				break
			}
		}
	}
	return n*3 >= len(hits) || len([]rune(q)) < 4
}

func webSearch(ctx context.Context, q string) (string, error) {
	q = squash(q)
	if q == "" {
		return "", errors.New("the search text is empty")
	}
	var why []string
	for _, e := range engines {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		p, err := e.get(ctx, q)
		var hits []hit
		if err == nil {
			if hits = e.parse(p.doc); !relevant(q, hits) {
				hits = nil
			}
		}
		if len(hits) == 0 {
			if err == nil {
				err = errors.New("no results")
			}
			log.Printf("search %s: %v", e.name, err)
			why = append(why, e.name+": "+err.Error())
			continue
		}
		var b strings.Builder
		fmt.Fprintf(&b, "Results from %s for: %s\n", e.name, q)
		for i, h := range hits[:min(len(hits), 8)] {
			fmt.Fprintf(&b, "\n%d. %s\n%s\n%s\n", i+1, h.title, h.url, clip(h.snippet, 350))
		}
		return b.String(), nil
	}
	return "", errors.New("the search gave no results (" + strings.Join(why, "; ") + ")")
}

func collect(items []*html.Node, link, snip func(*html.Node) bool, clean func(string) string) (out []hit) {
	for _, it := range items {
		a := find(it, link)
		h := hit{title: squash(inner(a)), url: clean(attr(a, "href")), snippet: squash(inner(find(it, snip)))}
		if h.title != "" && strings.HasPrefix(h.url, "http") {
			out = append(out, h)
		}
	}
	return out
}

func parseDDG(d *html.Node) []hit {
	items := findAll(d, func(n *html.Node) bool { return class("result")(n) && !class("result--ad")(n) })
	return collect(items, class("result__a"), class("result__snippet"), func(s string) string {
		if strings.HasPrefix(s, "//") {
			s = "https:" + s
		}
		u, err := url.Parse(s)
		if err != nil {
			return ""
		}
		if t := u.Query().Get("uddg"); t != "" {
			return t
		}
		if strings.HasSuffix(u.Hostname(), "duckduckgo.com") && u.Path == "/y.js" {
			return ""
		}
		return s
	})
}

func parseBing(d *html.Node) []hit {
	h2link := func(n *html.Node) bool {
		return n.Data == "a" && n.Parent != nil && n.Parent.Data == "h2"
	}
	return collect(findAll(d, class("b_algo")), h2link, func(n *html.Node) bool { return n.Data == "p" }, func(s string) string {
		u, err := url.Parse(s)
		if err != nil {
			return ""
		}
		if t := u.Query().Get("u"); strings.HasPrefix(u.Path, "/ck/") && strings.HasPrefix(t, "a1") {
			b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(t[2:], "="))
			if err != nil {
				return ""
			}
			return string(b)
		}
		return s
	})
}

func parseMojeek(d *html.Node) []hit {
	list := find(d, class("results-standard"))
	items := findAll(list, func(n *html.Node) bool { return n.Data == "li" })
	return collect(items, func(n *html.Node) bool {
		return n.Data == "a" && n.Parent != nil && n.Parent.Data == "h2"
	}, class("s"), func(s string) string { return s })
}
