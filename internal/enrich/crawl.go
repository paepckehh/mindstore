package enrich

import (
	"context"
	"net/url"
	"regexp"
	"strings"
)

type SiteCrawl struct {
	LLMsTxt     string
	SitemapURLs []string
	Pages       []PageData
}

var locRe = regexp.MustCompile(`(?is)<loc>\s*([^<\s]+)\s*</loc>`)

func sameSite(rawBase, candidate string) bool {
	bu, err := url.Parse(rawBase)
	if err != nil {
		return false
	}
	cu, err := url.Parse(candidate)
	if err != nil {
		return false
	}
	if cu.Scheme != "http" && cu.Scheme != "https" {
		return false
	}
	return strings.EqualFold(bu.Host, cu.Host)
}

// CrawlSite fetches llms.txt, sitemap.xml and entry/index pages of a site (depth 1).
func (f *Fetcher) CrawlSite(ctx context.Context, rawURL string, home PageData) SiteCrawl {
	var crawl SiteCrawl
	if strings.TrimSpace(home.BaseURL) != "" {
		rawURL = home.BaseURL
	}
	base, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return crawl
	}
	origin := base.Scheme + "://" + base.Host
	if body, _, _, err := f.fetchLimited(ctx, origin+"/llms.txt", "text/plain,text/markdown,*/*;q=0.5", 256<<10); err == nil {
		crawl.LLMsTxt = limitRunes(strings.TrimSpace(string(body)), 6000)
	}
	var sitemapSeen = map[string]bool{}
	var collectSitemap func(string, int)
	collectSitemap = func(smURL string, depth int) {
		if depth > 1 || sitemapSeen[smURL] {
			return
		}
		sitemapSeen[smURL] = true
		body, _, _, err := f.fetchLimited(ctx, smURL, "application/xml,text/xml,*/*;q=0.5", 512<<10)
		if err != nil {
			return
		}
		text := string(body)
		locs := locRe.FindAllStringSubmatch(text, 500)
		var children []string
		for _, m := range locs {
			u := strings.TrimSpace(m[1])
			if !sameSite(rawURL, u) {
				continue
			}
			if strings.Contains(strings.ToLower(smURL), "sitemap") && (strings.Contains(strings.ToLower(u), ".xml")) && depth == 0 {
				children = append(children, u)
				continue
			}
			if len(crawl.SitemapURLs) < 60 {
				crawl.SitemapURLs = append(crawl.SitemapURLs, u)
			}
		}
		for _, child := range children {
			if len(sitemapSeen) > 4 {
				break
			}
			collectSitemap(child, depth+1)
		}
	}
	collectSitemap(origin+"/sitemap.xml", 0)

	candidates := make([]string, 0, 10)
	seen := map[string]bool{}
	addCandidate := func(u string) {
		u = strings.TrimSpace(u)
		if u == "" || seen[u] || !sameSite(rawURL, u) {
			return
		}
		if isAssetURL(u) {
			return
		}
		seen[u] = true
		candidates = append(candidates, u)
	}
	for _, u := range crawl.SitemapURLs {
		addCandidate(u)
		if len(candidates) >= 8 {
			break
		}
	}
	for _, u := range home.Links {
		addCandidate(u)
		if len(candidates) >= 10 {
			break
		}
	}
	// Keep the crawl to entry/index pages only, never recursive.
	maxPages := 7
	for _, u := range candidates {
		if maxPages <= 0 {
			break
		}
		body, _, _, err := f.fetchLimited(ctx, u, "text/html,application/xhtml+xml;q=0.9,*/*;q=0.5", 256<<10)
		if err != nil {
			continue
		}
		pd := ParsePage(u, body)
		crawl.Pages = append(crawl.Pages, pd)
		maxPages--
	}
	return crawl
}

func isAssetURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return true
	}
	lower := strings.ToLower(u.Path)
	for _, ext := range []string{".css", ".js", ".mjs", ".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg", ".ico", ".woff", ".woff2", ".ttf", ".mp4", ".mp3", ".zip", ".gz", ".tar"} {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}

func limitRunes(v string, max int) string {
	r := []rune(v)
	if len(r) <= max {
		return v
	}
	return string(r[:max])
}
