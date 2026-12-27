package qa

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/html"

	"github.com/pya-h/JobMate/internal/netguard"
)

const (
	LinkOK              = "OK"
	LinkBroken          = "BROKEN"
	LinkSkippedAuthHost = "SKIPPED_AUTH_HOST"

	linkCheckConcurrency = 4
	linkCheckTimeout     = 8 * time.Second
)

type LinkStatus struct {
	URL    string `json:"url"`
	Status string `json:"status"`
	Code   int    `json:"code,omitempty"`
	Detail string `json:"detail,omitempty"`
}

var authGatedHosts = []string{
	"linkedin.com",
	"x.com",
	"twitter.com",
	"glassdoor.com",
}

func ExtractURLsFromHTML(rawHTML string) []string {
	doc, err := html.Parse(strings.NewReader(rawHTML))
	if err != nil {
		return nil
	}
	seen := make(map[string]struct{})
	var out []string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "a" {
			href := strings.TrimSpace(getAttr(n, "href"))
			if strings.HasPrefix(href, "http://") || strings.HasPrefix(href, "https://") {
				if _, dup := seen[href]; !dup {
					seen[href] = struct{}{}
					out = append(out, href)
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return out
}

func CheckLinksAsync(ctx context.Context, urls []string, client *http.Client) []LinkStatus {
	if len(urls) == 0 {
		return nil
	}
	if client == nil {
		client = netguard.NewHTTPClient(linkCheckTimeout, netguard.Options{})
	}

	results := make([]LinkStatus, len(urls))
	sem := make(chan struct{}, linkCheckConcurrency)
	var wg sync.WaitGroup
	for i, rawURL := range urls {
		if isAuthGatedHost(rawURL) {
			results[i] = LinkStatus{URL: rawURL, Status: LinkSkippedAuthHost, Detail: "bot-gated host skipped"}
			continue
		}
		wg.Add(1)
		go func(idx int, target string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				results[idx] = LinkStatus{URL: target, Status: LinkBroken, Detail: ctx.Err().Error()}
				return
			}
			results[idx] = checkSingleLink(ctx, client, target)
		}(i, rawURL)
	}
	wg.Wait()
	return results
}

func checkSingleLink(ctx context.Context, client *http.Client, target string) LinkStatus {
	code, err := probeMethod(ctx, client, http.MethodHead, target, false)
	if err == nil && code >= 200 && code < 400 {
		return LinkStatus{URL: target, Status: LinkOK, Code: code}
	}
	// Many servers reject HEAD (405/403/501) while allowing ranged GET.
	if err != nil || code == http.StatusMethodNotAllowed || code == http.StatusForbidden || code == http.StatusNotImplemented {
		getCode, getErr := probeMethod(ctx, client, http.MethodGet, target, true)
		if getErr == nil && getCode >= 200 && getCode < 400 {
			return LinkStatus{URL: target, Status: LinkOK, Code: getCode}
		}
		if getErr != nil {
			return LinkStatus{URL: target, Status: LinkBroken, Detail: getErr.Error()}
		}
		return LinkStatus{URL: target, Status: LinkBroken, Code: getCode, Detail: fmt.Sprintf("HTTP %d", getCode)}
	}
	return LinkStatus{URL: target, Status: LinkBroken, Code: code, Detail: fmt.Sprintf("HTTP %d", code)}
}

func probeMethod(ctx context.Context, client *http.Client, method, target string, ranged bool) (int, error) {
	reqCtx, cancel := context.WithTimeout(ctx, linkCheckTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, method, target, nil)
	if err != nil {
		return 0, fmt.Errorf("build link request: %w", err)
	}
	req.Header.Set("User-Agent", "JobMate-LinkChecker/0.1")
	if ranged {
		req.Header.Set("Range", "bytes=0-0")
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("request link: %w", err)
	}
	if resp == nil {
		return 0, fmt.Errorf("request link: empty response")
	}
	defer func() {
		if cErr := resp.Body.Close(); cErr != nil {
			_ = cErr
		}
	}()
	return resp.StatusCode, nil
}

func isAuthGatedHost(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	for _, g := range authGatedHosts {
		if host == g || strings.HasSuffix(host, "."+g) {
			return true
		}
	}
	return false
}
