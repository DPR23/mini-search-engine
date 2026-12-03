package crawler

import (
	"net/url"
	"path"
	"strings"
)

// skipExtensions are file types that are never HTML, so fetching them would
// waste the crawl budget.
var skipExtensions = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".svg": true, ".webp": true,
	".ico": true, ".pdf": true, ".zip": true, ".gz": true, ".tar": true, ".tgz": true,
	".mp3": true, ".mp4": true, ".mov": true, ".avi": true, ".webm": true, ".css": true,
	".js": true, ".json": true, ".xml": true, ".woff": true, ".woff2": true, ".ttf": true,
	".exe": true, ".dmg": true, ".apk": true, ".iso": true, ".bin": true,
}

// Normalize resolves href against base and canonicalizes it so the same page
// is not crawled twice under different spellings:
//
//   - only http/https URLs are kept (no mailto:, javascript:, ...)
//   - the #fragment and any user:password are removed
//   - scheme and host are lowercased, default ports are dropped
//   - an empty path becomes "/" and query parameters are sorted
func Normalize(base *url.URL, href string) (string, bool) {
	href = strings.TrimSpace(href)
	if href == "" || strings.HasPrefix(href, "#") {
		return "", false
	}
	u, err := url.Parse(href)
	if err != nil {
		return "", false
	}
	if base != nil {
		u = base.ResolveReference(u)
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		return "", false
	}
	u.Host = strings.ToLower(u.Host)
	if p := u.Port(); (u.Scheme == "http" && p == "80") || (u.Scheme == "https" && p == "443") {
		u.Host = strings.TrimSuffix(u.Host, ":"+p)
	}
	u.User = nil
	u.Fragment, u.RawFragment = "", ""
	if u.Path == "" {
		u.Path = "/"
	}
	if u.RawQuery != "" {
		u.RawQuery = u.Query().Encode()
	}
	return u.String(), true
}

// hostKey is the host used for same-site checks; "www." is ignored so that
// example.com and www.example.com count as the same site.
func hostKey(u *url.URL) string {
	return strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
}

func hasSkippedExtension(u *url.URL) bool {
	return skipExtensions[strings.ToLower(path.Ext(u.Path))]
}
