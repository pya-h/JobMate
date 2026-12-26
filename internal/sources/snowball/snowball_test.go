package snowball

import (
	"testing"

	"go.uber.org/goleak"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

func TestExtractSourcePatternsAndCommonCrawl(t *testing.T) {
	urls := []string{
		"https://boards.greenhouse.io/cloudflare/jobs/7462801",
		"https://jobs.lever.co/stripe/abc-123",
		"https://jobs.ashbyhq.com/linear/def-456",
		"https://apply.workable.com/acme/j/XYZ/",
		"https://acme.wd5.myworkdayjobs.com/en-US/Careers/job/Remote/Dev_R1",
		"https://beta.recruitee.com/o/backend-engineer",
		"https://gamma.jobs.personio.de/job/123",
		"https://boards.greenhouse.io/embed/job_board?for=embeddedco",
		"https://boards.greenhouse.io/api/v1/ignored",
	}
	got := ExtractBatch(urls, "test")
	if len(got) != 8 {
		t.Fatalf("expected 8 snowballed ATS sources, got %d: %#v", len(got), got)
	}

	ndjson := []byte(`{"url":"https://jobs.ashbyhq.com/notion/1"}` + "\n" + `{"url":"https://jobs.lever.co/figma/2"}` + "\n" + `bad-json`)
	cc := ParseCommonCrawlNDJSON(ndjson, "cc")
	if len(cc) != 2 {
		t.Fatalf("expected 2 common crawl sources, got %d", len(cc))
	}
}
