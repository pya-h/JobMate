package snowball

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/pya-h/JobMate/internal/sources/registry"
)

const DefaultCommonCrawlCDX = "https://index.commoncrawl.org/CC-MAIN-2025-05-index"

// SeedFromCommonCrawl queries a Common Crawl CDX endpoint for a URL pattern
// (e.g., "boards.greenhouse.io/*") and extracts deduplicated Type-B sources.
func SeedFromCommonCrawl(ctx context.Context, httpc *registry.Client, cdxEndpoint, pattern string, limit int) ([]registry.Source, error) {
	if cdxEndpoint == "" {
		cdxEndpoint = DefaultCommonCrawlCDX
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	q := url.Values{}
	q.Set("url", pattern)
	q.Set("output", "json")
	q.Set("limit", strconv.Itoa(limit))
	q.Set("fl", "url")
	target := strings.TrimRight(cdxEndpoint, "?") + "?" + q.Encode()

	resp, err := httpc.Get(ctx, target, "application/x-ndjson, application/json;q=0.9", "", "")
	if err != nil {
		return nil, fmt.Errorf("common crawl cdx query: %w", err)
	}
	sources, err := parseCommonCrawlNDJSON(resp.Body, "commoncrawl")
	if err != nil {
		return sources, err
	}
	return sources, nil
}

// ParseCommonCrawlNDJSON parses CDX NDJSON lines and snowballs ATS sources.
func ParseCommonCrawlNDJSON(body []byte, via string) []registry.Source {
	sources, scanErr := parseCommonCrawlNDJSON(body, via)
	if scanErr != nil {
		// Best-effort parser: return records collected before the scan failure.
		return sources
	}
	return sources
}

func parseCommonCrawlNDJSON(body []byte, via string) ([]registry.Source, error) {
	var urls []string
	sc := bufio.NewScanner(bytes.NewReader(body))
	sc.Buffer(make([]byte, 32*1024), 512*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var rec struct {
			URL string `json:"url"`
		}
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			continue
		}
		if rec.URL != "" {
			urls = append(urls, rec.URL)
		}
	}
	if err := sc.Err(); err != nil {
		return ExtractBatch(urls, via), fmt.Errorf("scan common crawl ndjson: %w", err)
	}
	return ExtractBatch(urls, via), nil
}
