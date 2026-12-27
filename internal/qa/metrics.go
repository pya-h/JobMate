package qa

import (
	"fmt"
	"regexp"
	"strings"

	"golang.org/x/net/html"

	"github.com/pya-h/JobMate/internal/domain"
)

const maxResumeMetricCap = 6

// Match measurable numeric claims while ignoring plain standalone years (2024)
// and common technical tokens like p99, HTTP/2, v2, or Go 1.26.
var (
	quantMetricRE = regexp.MustCompile(`(?i)(?:^|[\s(])([$€£]?\d+(?:[.,]\d+)?\s*(?:%|x\b|ms\b|s\b|k\b|m\b|b\b|\+))`)
	skipTechNumRE = regexp.MustCompile(`(?i)\b(?:p\d{2}|v\d+|http/\d|go\s+1\.\d+|es\d+)\b`)
)

// VerifyMetricProvenance checks every data-kb-ref bullet and project summary
// against metrics belonging specifically to that owning entity_id, rejecting
// ungrounded or cross-attributed numbers.
func VerifyMetricProvenance(resumeHTML string, kb domain.CompiledKB) ([]Issue, int) {
	doc, err := html.Parse(strings.NewReader(resumeHTML))
	if err != nil {
		return nil, 0
	}
	var issues []Issue
	metricCount := 0

	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "li" {
			ref := getAttr(n, "data-kb-ref")
			if strings.HasPrefix(ref, "bullet:") {
				text := collectText(n)
				nums := extractMetrics(text)
				metricCount += len(nums)
				issues = append(issues, checkElementMetrics(ref, text, kb)...)
			}
		}
		if n.Type == html.ElementNode && n.Data == "article" {
			ref := getAttr(n, "data-kb-ref")
			if strings.HasPrefix(ref, "project:") || strings.HasPrefix(ref, "proud:") {
				for c := n.FirstChild; c != nil; c = c.NextSibling {
					if c.Type == html.ElementNode && c.Data == "p" {
						text := collectText(c)
						nums := extractMetrics(text)
						metricCount += len(nums)
						issues = append(issues, checkElementMetrics(ref, text, kb)...)
					}
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)

	if metricCount > maxResumeMetricCap {
		issues = append(issues, Issue{
			Code:    "METRIC_CAP_EXCEEDED",
			Doc:     "resume.html",
			Message: fmt.Sprintf("resume contains %d metrics (recommended cap: %d)", metricCount, maxResumeMetricCap),
			Sev:     SeverityWarn,
		})
	}
	return issues, metricCount
}

func checkElementMetrics(kbRef, text string, kb domain.CompiledKB) []Issue {
	nums := extractMetrics(text)
	if len(nums) == 0 {
		return nil
	}
	entityID := entityIDFromRef(kbRef)
	allowed := allowedMetricsForEntity(entityID, kbRef, kb)

	var issues []Issue
	for _, num := range nums {
		norm := normalizeMetric(num)
		if _, ok := allowed[norm]; ok {
			continue
		}
		owner := findOtherMetricOwner(norm, entityID, kb)
		if owner != "" {
			issues = append(issues, Issue{
				Code:    "WRONG_ROLE_METRIC",
				Doc:     "resume.html",
				KBRef:   kbRef,
				Snippet: num,
				Message: fmt.Sprintf("metric %q belongs to %s, not %s", num, owner, entityID),
				Sev:     SeverityError,
			})
		} else {
			issues = append(issues, Issue{
				Code:    "UNGROUNDED_METRIC",
				Doc:     "resume.html",
				KBRef:   kbRef,
				Snippet: num,
				Message: fmt.Sprintf("metric %q is not verified for %s", num, entityID),
				Sev:     SeverityError,
			})
		}
	}
	return issues
}

func entityIDFromRef(ref string) string {
	parts := strings.Split(ref, ":")
	if len(parts) >= 2 {
		return parts[1]
	}
	return ref
}

func allowedMetricsForEntity(entityID, fullRef string, kb domain.CompiledKB) map[string]struct{} {
	allowed := make(map[string]struct{})
	addText := func(s string) {
		for _, m := range extractMetrics(s) {
			allowed[normalizeMetric(m)] = struct{}{}
		}
	}
	for _, vm := range kb.VerifiedMetrics {
		if vm.EntityID == entityID || vm.EntityID == fullRef {
			allowed[normalizeMetric(vm.Value+vm.Unit)] = struct{}{}
			allowed[normalizeMetric(vm.Value)] = struct{}{}
		}
	}
	for _, e := range kb.Experiences {
		if e.ID != entityID {
			continue
		}
		for _, b := range e.Bullets {
			addText(b.Text)
		}
	}
	for _, p := range kb.Projects {
		if p.ID != entityID {
			continue
		}
		for _, b := range p.Bullets {
			addText(b.Text)
		}
	}
	for _, p := range kb.Projects {
		if p.ID == currentEntity {
			continue
		}
		for _, b := range p.Bullets {
			for _, m := range extractMetrics(b.Text) {
				if normalizeMetric(m) == normMetric {
					return p.ID
				}
			}
		}
	}
	for _, pp := range kb.ProudProjects {
		if pp.ID != entityID {
			continue
		}
		addText(pp.Summary)
		for _, im := range pp.ImpactMetrics {
			addText(im)
		}
	}
	return allowed
}

func findOtherMetricOwner(normMetric, currentEntity string, kb domain.CompiledKB) string {
	for _, vm := range kb.VerifiedMetrics {
		if vm.EntityID == currentEntity {
			continue
		}
		if normalizeMetric(vm.Value+vm.Unit) == normMetric || normalizeMetric(vm.Value) == normMetric {
			return vm.EntityID
		}
	}
	for _, e := range kb.Experiences {
		if e.ID == currentEntity {
			continue
		}
		for _, b := range e.Bullets {
			for _, m := range extractMetrics(b.Text) {
				if normalizeMetric(m) == normMetric {
					return e.ID
				}
			}
		}
	}
	for _, p := range kb.Projects {
		if p.ID == currentEntity {
			continue
		}
		for _, b := range p.Bullets {
			for _, m := range extractMetrics(b.Text) {
				if normalizeMetric(m) == normMetric {
					return p.ID
				}
			}
		}
	}
	for _, pp := range kb.ProudProjects {
		if pp.ID == currentEntity {
			continue
		}
		for _, m := range extractMetrics(pp.Summary + " " + strings.Join(pp.ImpactMetrics, " ")) {
			if normalizeMetric(m) == normMetric {
				return pp.ID
			}
		}
	}
	return ""
}

func extractMetrics(text string) []string {
	cleaned := skipTechNumRE.ReplaceAllString(text, " ")
	submatches := quantMetricRE.FindAllStringSubmatch(cleaned, -1)
	seen := make(map[string]struct{})
	var out []string
	for _, sm := range submatches {
		if len(sm) < 2 {
			continue
		}
		val := strings.TrimSpace(sm[1])
		key := normalizeMetric(val)
		if key == "" {
			continue
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, val)
	}
	return out
}

func normalizeMetric(s string) string {
	repl := strings.NewReplacer(",", "", " ", "")
	return strings.ToLower(strings.TrimSpace(repl.Replace(s)))
}
