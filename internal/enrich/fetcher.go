// Package enrich fetches bookmark favicons and site metadata with SSRF-safe HTTP.
package enrich

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"
)

const (
	maxHTMLBytes = 1 << 20
	maxIconBytes = 512 << 10
)

var blockedNets = mustCIDRs(
	"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
	"172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24", "192.168.0.0/16",
	"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4",
	"::/128", "::1/128", "fc00::/7", "fe80::/10", "ff00::/8",
)

func mustCIDRs(list ...string) []*net.IPNet {
	out := make([]*net.IPNet, 0, len(list))
	for _, s := range list {
		_, n, err := net.ParseCIDR(s)
		if err == nil {
			out = append(out, n)
		}
	}
	return out
}

func allowedIP(ip net.IP, allowPrivate bool) bool {
	if allowPrivate {
		return true
	}
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
		return false
	}
	for _, n := range blockedNets {
		if n.Contains(ip) {
			return false
		}
	}
	return ip.IsGlobalUnicast()
}

type Fetcher struct {
	Client       *http.Client
	AllowPrivate bool
}

func NewFetcher(allowPrivate bool) *Fetcher {
	f := &Fetcher{AllowPrivate: allowPrivate}
	transport := &http.Transport{
		Proxy:                 nil,
		MaxIdleConns:          8,
		IdleConnTimeout:       30 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
		ForceAttemptHTTP2:     true,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			d := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
			var lastErr error = errors.New("blocked or unresolvable address")
			for _, ipa := range ips {
				if !allowedIP(ipa.IP, f.AllowPrivate) {
					continue
				}
				conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(ipa.IP.String(), port))
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			return nil, lastErr
		},
	}
	f.Client = &http.Client{
		Timeout:   15 * time.Second,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			return f.validateURL(req.URL)
		},
	}
	return f
}

func (f *Fetcher) validateURL(u *url.URL) error {
	if u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("invalid url scheme")
	}
	if u.User != nil {
		return errors.New("url credentials not allowed")
	}
	host := u.Hostname()
	if host == "" {
		return errors.New("missing host")
	}
	if ip := net.ParseIP(host); ip != nil && !allowedIP(ip, f.AllowPrivate) {
		return errors.New("blocked address")
	}
	return nil
}

func (f *Fetcher) fetchLimited(ctx context.Context, rawURL string, accept string, limit int64) ([]byte, string, string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, "", "", err
	}
	if err := f.validateURL(u); err != nil {
		return nil, "", "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, "", "", err
	}
	req.Header.Set("User-Agent", "mindstore/bookmark-enricher")
	req.Header.Set("Accept", accept)
	resp, err := f.Client.Do(req)
	if err != nil {
		return nil, "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", "", fmt.Errorf("upstream status %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, "", "", err
	}
	if int64(len(b)) > limit {
		return nil, "", "", errors.New("response too large")
	}
	return b, resp.Header.Get("Content-Type"), resp.Request.URL.String(), nil
}

type IconLink struct {
	URL   string
	Type  string
	Rel   string
	Score int
}

type PageData struct {
	Title       string
	Description string
	Keywords    string
	Headings    []string
	Links       []string
	Icons       []IconLink
	BaseURL     string
}

type Favicon struct {
	Data    []byte
	Media   string
	IconURL string
	Page    PageData
}

var svgActiveRe = regexp.MustCompile(`(?i)<\s*(script|foreignobject|iframe|embed|object)\b|\bon[a-z]+\s*=|javascript\s*:|<!entity`)

// ValidateFavicon detects the image type and rejects active SVG content.
func ValidateFavicon(data []byte, hint string) (string, error) {
	if len(data) == 0 {
		return "", errors.New("empty favicon")
	}
	if len(data) > maxIconBytes {
		return "", errors.New("favicon too large")
	}
	head := bytes.TrimSpace(data)
	if len(head) > 8*1024 {
		head = head[:8*1024]
	}
	lowerHead := bytes.ToLower(head)
	if bytes.Contains(lowerHead, []byte("<svg")) {
		if svgActiveRe.Match(data) {
			return "", errors.New("active svg favicon rejected")
		}
		return "image/svg+xml", nil
	}
	switch {
	case bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png", nil
	case bytes.HasPrefix(data, []byte{0xff, 0xd8, 0xff}):
		return "image/jpeg", nil
	case bytes.HasPrefix(data, []byte("GIF87a")) || bytes.HasPrefix(data, []byte("GIF89a")):
		return "image/gif", nil
	case len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")):
		return "image/webp", nil
	case len(data) >= 4 && data[0] == 0 && data[1] == 0 && data[2] == 1 && data[3] == 0:
		return "image/x-icon", nil
	}
	hint = strings.ToLower(strings.TrimSpace(strings.Split(hint, ";")[0]))
	if strings.HasPrefix(hint, "image/") && hint != "image/svg+xml" {
		return hint, nil
	}
	return "", errors.New("unsupported favicon type")
}

func ParsePage(rawURL string, body []byte) PageData {
	pd := PageData{BaseURL: rawURL}
	z := html.NewTokenizer(bytes.NewReader(body))
	inTitle := false
	headingTag := ""
	var titleBuf strings.Builder
	var headingBuf strings.Builder
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			break
		}
		tok := z.Token()
		switch tt {
		case html.StartTagToken, html.SelfClosingTagToken:
			switch strings.ToLower(tok.Data) {
			case "title":
				inTitle = true
			case "base":
				if href := attr(tok, "href"); href != "" {
					if abs := resolveURL(rawURL, href); abs != "" {
						pd.BaseURL = abs
					}
				}
			case "meta":
				name := strings.ToLower(attr(tok, "name"))
				prop := strings.ToLower(attr(tok, "property"))
				content := strings.TrimSpace(attr(tok, "content"))
				if content == "" {
					continue
				}
				switch {
				case name == "description" || prop == "og:description":
					if pd.Description == "" {
						pd.Description = content
					}
				case name == "keywords":
					pd.Keywords = content
				}
			case "h1", "h2", "h3":
				headingTag = strings.ToLower(tok.Data)
				headingBuf.Reset()
			case "a":
				if href := attr(tok, "href"); href != "" {
					if abs := resolveURL(pd.BaseURL, href); abs != "" {
						if len(pd.Links) < 80 {
							pd.Links = append(pd.Links, abs)
						}
					}
				}
			case "link":
				rel := strings.ToLower(attr(tok, "rel"))
				if !strings.Contains(rel, "icon") && rel != "shortcut" {
					continue
				}
				href := attr(tok, "href")
				if href == "" {
					continue
				}
				abs := resolveURL(pd.BaseURL, href)
				if abs == "" {
					continue
				}
				typ := strings.ToLower(strings.TrimSpace(attr(tok, "type")))
				score := 0
				if strings.Contains(typ, "svg") || strings.HasSuffix(strings.ToLower(absolutePath(abs)), ".svg") {
					score += 1000
				}
				if strings.Contains(rel, "apple-touch-icon") {
					score += 300
				}
				if strings.Contains(rel, "mask-icon") {
					score += 150
				}
				sizes := attr(tok, "sizes")
				maxSize := 0
				for _, sz := range strings.Fields(sizes) {
					if sz == "any" {
						maxSize = max(maxSize, 512)
						continue
					}
					parts := strings.SplitN(strings.ToLower(sz), "x", 2)
					if len(parts) == 2 {
						if v, err := strconv.Atoi(parts[0]); err == nil && v > maxSize {
							maxSize = v
						}
					}
				}
				score += maxSize
				pd.Icons = append(pd.Icons, IconLink{URL: abs, Type: typ, Rel: rel, Score: score})
			}
		case html.TextToken:
			if inTitle {
				titleBuf.WriteString(tok.Data)
			}
			if headingTag != "" {
				headingBuf.WriteString(tok.Data)
			}
		case html.EndTagToken:
			name := strings.ToLower(tok.Data)
			if name == "title" {
				inTitle = false
			}
			if headingTag != "" && name == headingTag {
				if h := strings.Join(strings.Fields(headingBuf.String()), " "); h != "" && len(pd.Headings) < 20 {
					pd.Headings = append(pd.Headings, h)
				}
				headingTag = ""
				headingBuf.Reset()
			}
		}
	}
	pd.Title = strings.Join(strings.Fields(titleBuf.String()), " ")
	return pd
}

func attr(tok html.Token, key string) string {
	for _, a := range tok.Attr {
		if strings.EqualFold(a.Key, key) {
			return a.Val
		}
	}
	return ""
}

func absolutePath(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	return u.Path
}

func resolveURL(base, ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.HasPrefix(strings.ToLower(ref), "data:") || strings.HasPrefix(strings.ToLower(ref), "javascript:") {
		return ""
	}
	bu, err := url.Parse(base)
	if err != nil {
		return ""
	}
	ru, err := url.Parse(ref)
	if err != nil {
		return ""
	}
	res := bu.ResolveReference(ru)
	if res.Scheme != "http" && res.Scheme != "https" {
		return ""
	}
	return res.String()
}

func (f *Fetcher) FetchFavicon(ctx context.Context, rawURL string) (*Favicon, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, err
	}
	if err := f.validateURL(u); err != nil {
		return nil, err
	}
	page := PageData{BaseURL: u.String()}
	body, _, finalURL, pageErr := f.fetchLimited(ctx, u.String(), "text/html,application/xhtml+xml;q=0.9,*/*;q=0.5", maxHTMLBytes)
	if pageErr == nil {
		base := finalURL
		if base == "" {
			base = u.String()
		}
		page = ParsePage(base, body)
	}
	candidates := append([]IconLink(nil), page.Icons...)
	sort.SliceStable(candidates, func(i, j int) bool { return candidates[i].Score > candidates[j].Score })
	baseU, err := url.Parse(page.BaseURL)
	if err != nil || baseU.Host == "" {
		baseU = u
	}
	fallback := baseU.ResolveReference(&url.URL{Path: "/favicon.ico"}).String()
	candidates = append(candidates, IconLink{URL: fallback, Type: "image/x-icon"})
	seen := map[string]bool{}
	var lastErr error = pageErr
	for _, c := range candidates {
		if c.URL == "" || seen[c.URL] {
			continue
		}
		seen[c.URL] = true
		data, ctype, _, err := f.fetchLimited(ctx, c.URL, "image/*,*/*;q=0.5", maxIconBytes)
		if err != nil {
			lastErr = err
			continue
		}
		media, err := ValidateFavicon(data, ctype)
		if err != nil {
			lastErr = err
			continue
		}
		return &Favicon{Data: data, Media: media, IconURL: c.URL, Page: page}, nil
	}
	if lastErr == nil {
		lastErr = errors.New("no favicon found")
	}
	return nil, lastErr
}
