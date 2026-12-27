package adapters

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/sources/registry"
)

const (
	// Workday CXS endpoints clamp or reject limit > 20 across many tenants.
	workdayPageLimit = 20
	workdayMaxPages  = 5
)

// Workday CXS: POST https://{tenant}.wd{N}.myworkdayjobs.com/wday/cxs/{tenant}/{site}/jobs
type workdayAdapter struct{ now func() time.Time }

func (a workdayAdapter) Name() string { return "workday" }

func (a workdayAdapter) Fetch(ctx context.Context, src registry.Source, httpc *registry.Client) (FetchResult, error) {
	baseHost, siteBase := workdayBases(src.EndpointURL)
	res := FetchResult{}
	now := a.now()

	for page := 0; page < workdayMaxPages; page++ {
		reqBody, err := json.Marshal(map[string]any{
			"appliedFacets": map[string]any{},
			"limit":         workdayPageLimit,
			"offset":        page * workdayPageLimit,
			"searchText":    "",
		})
		if err != nil {
			return res, fmt.Errorf("workday marshal request: %w", err)
		}
		resp, err := httpc.PostJSON(ctx, src.EndpointURL, reqBody)
		if err != nil {
			if page > 0 && len(res.Jobs) > 0 {
				return res, formatRespErr("workday", err)
			}
			return FetchResult{StatusCode: resp.StatusCode}, formatRespErr("workday", err)
		}
		res.StatusCode = resp.StatusCode

		var payload struct {
			Total       int `json:"total"`
			JobPostings []struct {
				Title         string `json:"title"`
				ExternalPath  string `json:"externalPath"`
				LocationsText string `json:"locationsText"`
				PostedOn      string `json:"postedOn"`
			} `json:"jobPostings"`
		}
		if err := json.Unmarshal(resp.Body, &payload); err != nil {
			return res, domain.NewError(domain.ErrKindValidationFailed, "workday", "invalid json", err)
		}
		if len(payload.JobPostings) == 0 {
			break
		}
		for _, p := range payload.JobPostings {
			applyURL := baseHost + siteBase + p.ExternalPath
			if !strings.HasPrefix(p.ExternalPath, "/") {
				applyURL = baseHost + siteBase + "/" + p.ExternalPath
			}
			job, ok := buildNormalizedJob(
				src,
				"workday",
				p.ExternalPath,
				p.Title,
				src.Name,
				applyURL,
				p.LocationsText,
				p.Title+" "+p.LocationsText,
				ParseRelativePostedDate(p.PostedOn, now),
				nil,
				nil,
				now,
			)
			if !ok {
				continue
			}
			res.Jobs = append(res.Jobs, job)
			res.DiscoveredURLs = append(res.DiscoveredURLs, job.ApplyURL)
		}
		if (page+1)*workdayPageLimit >= payload.Total || len(payload.JobPostings) < workdayPageLimit {
			break
		}
	}
	return res, nil
}

func workdayBases(endpoint string) (origin, sitePrefix string) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", ""
	}
	origin = u.Scheme + "://" + u.Host
	// /wday/cxs/{tenant}/{site}/jobs -> /{site}
	segs := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(segs) >= 4 && segs[0] == "wday" && segs[1] == "cxs" {
		return origin, "/" + segs[3]
	}
	return origin, ""
}
