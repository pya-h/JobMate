// Package form implements 3-layer progressive ATS form capture, deterministic
// field ontology mapping, Jaro-Winkler dropdown matching with a country canary,
// policy/anti-bot gate detectors (zero CAPTCHA solving or stealth), and smart
// answers grounded in answer_bank, star_stories, proud_projects, and solved_problems.
package form

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"

	"github.com/pya-h/JobMate/internal/browser/cdp"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/fetch"
	"github.com/pya-h/JobMate/internal/netguard"
)

const (
	defaultFormTimeout = 15 * time.Second
	maxFormBodyBytes   = 4 * 1024 * 1024
)

// BrowserCapturer abstracts Layer-2/3 CDP DOM and SPA XHR capture for tests.
type BrowserCapturer interface {
	CaptureForm(ctx context.Context, rawURL string) (cdp.PageCapture, error)
}

// CaptureOptions configures progressive form capture.
type CaptureOptions struct {
	JobID      string
	HTTPClient *http.Client
	Browser    BrowserCapturer
	Now        func() time.Time
}

// CaptureResult bundles the normalized form schema alongside raw text and gate flags.
type CaptureResult struct {
	Schema              domain.CapturedFormSchema `json:"schema"`
	VisibleText         string                    `json:"-"`
	HasAntiBotGate      bool                      `json:"has_antibot_gate"`
	AntiBotDetail       string                    `json:"antibot_detail,omitempty"`
	HasAuthGate         bool                      `json:"has_auth_gate"`
	AuthDetail          string                    `json:"auth_detail,omitempty"`
	HasEmailCodeGate    bool                      `json:"has_email_code_gate"`
	EmailCodeDetail     string                    `json:"email_code_detail,omitempty"`
	ATSVendor           string                    `json:"ats_vendor,omitempty"`
	FormSchemaHash      string                    `json:"form_schema_hash,omitempty"`
	PrimaryBlocker      domain.BlockerCode        `json:"primary_blocker,omitempty"`
	PrimaryBlockerNotes string                    `json:"primary_blocker_notes,omitempty"`
}

// CaptureForm escalates cleanly across Layer 1 (ATS JSON / static HTTP HTML),
// Layer 2 (plain-CDP DOM), and Layer 3 (SPA XHR JSON intercept).
func CaptureForm(ctx context.Context, rawURL string, opts CaptureOptions) (CaptureResult, error) {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn().UTC()
	hc := opts.HTTPClient
	if hc == nil {
		hc = netguard.NewHTTPClient(defaultFormTimeout, netguard.Options{})
	}

	target := strings.TrimSpace(rawURL)
	u, err := url.Parse(target)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return CaptureResult{}, domain.NewError(domain.ErrKindValidationFailed, "form.CaptureForm", "invalid apply URL", domain.ErrValidationFailed)
	}

	res := CaptureResult{
		Schema: domain.CapturedFormSchema{
			JobID:         opts.JobID,
			ApplyURL:      target,
			CapturedAt:    now,
			CaptureLayer:  domain.CaptureLayerNone,
			Capturability: domain.CapturabilityBlockedSPA,
		},
	}

	// Layer 1A: Greenhouse public questions JSON API (zero browser RAM).
	if probe, ok := fetch.ResolveATSProbe(target); ok {
		res.ATSVendor = probe.ATSType
		if probe.ATSType == "greenhouse" {
			ghURL := probe.APIURL
			if !strings.Contains(ghURL, "questions=true") {
				if strings.Contains(ghURL, "?") {
					ghURL += "&questions=true"
				} else {
					ghURL += "?questions=true"
				}
			}
			body, status, fetchErr := httpGetBytes(ctx, hc, ghURL)
			if fetchErr == nil && status == http.StatusOK {
				fields, hasCL, extraText, parseErr := ParseGreenhouseQuestionsWithText(body)
				if parseErr == nil && len(fields) > 0 {
					vis := strings.TrimSpace(strings.Join(fieldLabels(fields), "\n") + "\n" + extraText)
					res.Schema.CaptureLayer = domain.CaptureLayerHTTPHTTP
					res.Schema.Fields = fields
					res.Schema.HasCoverLetterInput = hasCL
					res.VisibleText = vis
					res.FormSchemaHash = ComputeSchemaHash(res.Schema.Fields)
					applyGateDetectors(&res, extraText, vis, fields)
					res.Schema.Capturability = finalizeCapturability(res)
					return res, nil
				}
			}
		}
		// Lever public apply form renders plain static HTML at /{org}/{id}/apply.
		if probe.ATSType == "lever" && !strings.HasSuffix(strings.TrimRight(u.Path, "/"), "/apply") {
			lu := *u
			lu.Path = strings.TrimRight(lu.Path, "/") + "/apply"
			target = lu.String()
			res.Schema.ApplyURL = target
		}
	}

	// Layer 1B: Static HTTP HTML form extraction.
	body, status, fetchErr := httpGetBytes(ctx, hc, target)
	if fetchErr == nil && status >= 200 && status < 300 && len(body) > 0 {
		htmlStr := string(body)
		fields, visText, hasCL := ParseHTMLForm(htmlStr)
		applyGateDetectors(&res, htmlStr, visText, fields)
		if len(fields) > 0 {
			res.Schema.CaptureLayer = domain.CaptureLayerHTTPHTTP
			res.Schema.Fields = fields
			res.Schema.HasCoverLetterInput = hasCL
			res.VisibleText = visText
			res.FormSchemaHash = ComputeSchemaHash(fields)
			res.Schema.Capturability = finalizeCapturability(res)
			return res, nil
		}
		if res.HasAntiBotGate || res.HasAuthGate || res.HasEmailCodeGate {
			res.VisibleText = visText
			res.Schema.Capturability = finalizeCapturability(res)
			return res, nil
		}
	}

	// Layer 2 & 3: Plain-CDP DOM snapshot + SPA XHR JSON intercept.
	if opts.Browser != nil {
		capRes, bErr := opts.Browser.CaptureForm(ctx, target)
		if bErr == nil {
			fields, visText, hasCL := ParseHTMLForm(capRes.HTML)
			if visText == "" {
				visText = capRes.VisibleText
			}
			applyGateDetectors(&res, capRes.HTML, capRes.VisibleText+"\n"+visText, fields)
			var xhrFields []domain.FormField
			var xhrCL bool
			for _, payload := range capRes.XHRJSON {
				candFields, candCL := ParseSPAXHRJSON([]byte(payload))
				if len(candFields) > len(xhrFields) {
					xhrFields = candFields
					xhrCL = candCL
				}
			}
			// Prefer intercepted SPA XHR schema when DOM only surfaced trivial chrome inputs.
			if len(xhrFields) > 0 && (len(fields) == 0 || (len(fields) <= 2 && len(xhrFields) > len(fields))) {
				applyGateDetectors(&res, "", strings.Join(fieldLabels(xhrFields), "\n"), xhrFields)
				res.Schema.CaptureLayer = domain.CaptureLayerSPAXHRIntercept
				res.Schema.Fields = xhrFields
				res.Schema.HasCoverLetterInput = xhrCL
				res.VisibleText = visText
				res.FormSchemaHash = ComputeSchemaHash(xhrFields)
				res.Schema.Capturability = finalizeCapturability(res)
				return res, nil
			}
			if len(fields) > 0 {
				res.Schema.CaptureLayer = domain.CaptureLayerCDPDOM
				res.Schema.Fields = fields
				res.Schema.HasCoverLetterInput = hasCL
				res.VisibleText = visText
				res.FormSchemaHash = ComputeSchemaHash(fields)
				res.Schema.Capturability = finalizeCapturability(res)
				return res, nil
			}
			res.VisibleText = visText
			res.Schema.Capturability = finalizeCapturability(res)
			return res, nil
		}
		res.Schema.BlockerDetail = bErr.Error()
	}

	if fetchErr != nil && res.Schema.BlockerDetail == "" {
		res.Schema.BlockerDetail = fetchErr.Error()
	} else if status >= 400 && res.Schema.BlockerDetail == "" {
		res.Schema.BlockerDetail = fmt.Sprintf("http %d", status)
	}
	res.Schema.Capturability = finalizeCapturability(res)
	return res, nil
}

// ParseGreenhouseQuestionsJSON parses Greenhouse ?questions=true responses into FormFields.
func ParseGreenhouseQuestionsJSON(data []byte) ([]domain.FormField, bool, error) {
	fields, hasCL, _, err := ParseGreenhouseQuestionsWithText(data)
	return fields, hasCL, err
}

// ParseGreenhouseQuestionsWithText parses Greenhouse ?questions=true responses
// and returns extracted description and compliance prose for gate detection.
func ParseGreenhouseQuestionsWithText(data []byte) ([]domain.FormField, bool, string, error) {
	var payload struct {
		Questions []struct {
			Label       string `json:"label"`
			Required    bool   `json:"required"`
			Description string `json:"description"`
			Fields      []struct {
				Name   string `json:"name"`
				Type   string `json:"type"`
				Values []struct {
					Label string `json:"label"`
					Value any    `json:"value"`
				} `json:"values"`
			} `json:"fields"`
		} `json:"questions"`
		Compliance []struct {
			Type        string `json:"type"`
			Description string `json:"description"`
			Required    bool   `json:"required"`
		} `json:"compliance"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, false, "", fmt.Errorf("parse greenhouse questions: %w", err)
	}
	var fields []domain.FormField
	var extraBuf strings.Builder
	hasCL := false
	for qi, q := range payload.Questions {
		label := strings.TrimSpace(q.Label)
		if desc := cleanText(stripBasicTags(q.Description)); desc != "" {
			extraBuf.WriteString(desc)
			extraBuf.WriteByte('\n')
		}
		for fi, f := range q.Fields {
			inType := normalizeGHType(f.Type)
			opts := make([]string, 0, len(f.Values))
			for _, v := range f.Values {
				if strings.TrimSpace(v.Label) != "" {
					opts = append(opts, strings.TrimSpace(v.Label))
				}
			}
			ll := strings.ToLower(label + " " + f.Name)
			if strings.Contains(ll, "cover_letter") || strings.Contains(ll, "cover letter") {
				hasCL = true
			}
			fields = append(fields, domain.FormField{
				ID:        fmt.Sprintf("gh_%d_%d", qi, fi),
				Name:      f.Name,
				Label:     label,
				InputType: inType,
				Required:  q.Required,
				Options:   opts,
			})
		}
	}
	for _, c := range payload.Compliance {
		if desc := cleanText(stripBasicTags(c.Description)); desc != "" {
			extraBuf.WriteString(desc)
			extraBuf.WriteByte('\n')
		}
	}
	return fields, hasCL, strings.TrimSpace(extraBuf.String()), nil
}

func stripBasicTags(raw string) string {
	if !strings.Contains(raw, "<") {
		return raw
	}
	doc, err := html.Parse(strings.NewReader(raw))
	if err != nil {
		return raw
	}
	return nodeText(doc)
}

func normalizeGHType(t string) string {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "input_text":
		return "text"
	case "input_file":
		return "file"
	case "textarea":
		return "textarea"
	case "multi_value_single_select":
		return "select"
	case "multi_value_multi_select":
		return "checkbox"
	case "input_hidden":
		return "hidden"
	default:
		return strings.ToLower(strings.TrimSpace(t))
	}
}

// ParseHTMLForm extracts form controls, associated labels, maxlength, options,
// and visible text from plain or CDP-captured HTML.
func ParseHTMLForm(rawHTML string) ([]domain.FormField, string, bool) {
	doc, err := html.Parse(strings.NewReader(rawHTML))
	if err != nil {
		return nil, "", false
	}

	labelsByFor := make(map[string]string)
	textByID := make(map[string]string)
	var visibleBuf strings.Builder
	var collectMeta func(*html.Node)
	collectMeta = func(n *html.Node) {
		switch n.Type {
		case html.ElementNode:
			if n.Data == "script" || n.Data == "style" || n.Data == "noscript" || n.Data == "option" {
				return
			}
			if id := attr(n, "id"); id != "" {
				if txt := cleanText(nodeText(n)); txt != "" && len(txt) < 300 {
					textByID[id] = txt
				}
			}
			if n.Data == "label" {
				if target := attr(n, "for"); target != "" {
					if txt := cleanText(nodeText(n)); txt != "" {
						labelsByFor[target] = txt
					}
				}
			}
		case html.TextNode:
			t := cleanText(n.Data)
			if t != "" {
				visibleBuf.WriteString(t)
				visibleBuf.WriteByte('\n')
			}
		case html.ErrorNode, html.DocumentNode, html.CommentNode, html.DoctypeNode, html.RawNode:
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			collectMeta(c)
		}
	}
	collectMeta(doc)

	var fields []domain.FormField
	radioIdxByName := make(map[string]int)
	hasCL := false
	idx := 0
	var walk func(*html.Node, string, string)
	walk = func(n *html.Node, parentLabel, fieldsetLabel string) {
		if n.Type == html.ElementNode {
			if n.Data == "script" || n.Data == "style" || n.Data == "noscript" {
				return
			}
			curLabel := parentLabel
			curFieldset := fieldsetLabel
			switch n.Data {
			case "fieldset":
				if leg := findLegendText(n); leg != "" {
					curFieldset = leg
					curLabel = leg
				}
			case "label":
				if txt := cleanText(nodeText(n)); txt != "" {
					curLabel = txt
				}
			}
			switch n.Data {
			case "input", "textarea", "select":
				inType := strings.ToLower(attr(n, "type"))
				if n.Data == "textarea" {
					inType = "textarea"
				} else if n.Data == "select" {
					inType = "select"
				} else if inType == "" {
					inType = "text"
				}
				if inType == "hidden" || inType == "submit" || inType == "button" || inType == "reset" || inType == "image" {
					return
				}
				id := attr(n, "id")
				name := attr(n, "name")
				req := hasAttr(n, "required") || strings.EqualFold(attr(n, "aria-required"), "true")
				if inType == "radio" && name != "" {
					optLabel := resolveLabel(n, id, labelsByFor, textByID, parentLabel)
					if optLabel == "" || strings.EqualFold(optLabel, name) || (curFieldset != "" && strings.EqualFold(optLabel, curFieldset)) {
						optLabel = cleanText(attr(n, "value"))
					}
					if prevIdx, exists := radioIdxByName[name]; exists {
						if optLabel != "" {
							fields[prevIdx].Options = append(fields[prevIdx].Options, optLabel)
						}
						if req {
							fields[prevIdx].Required = true
						}
						return
					}
					groupLabel := curFieldset
					if groupLabel == "" {
						groupLabel = parentLabel
					}
					if groupLabel == "" {
						groupLabel = optLabel
					}
					idx++
					fid := name
					if fid == "" {
						fid = fmt.Sprintf("f_%d", idx)
					}
					var opts []string
					if optLabel != "" {
						opts = append(opts, optLabel)
					}
					radioIdxByName[name] = len(fields)
					fields = append(fields, domain.FormField{
						ID:        fid,
						Name:      name,
						Label:     groupLabel,
						InputType: "radio",
						Required:  req,
						Options:   opts,
					})
					return
				}
				label := resolveLabel(n, id, labelsByFor, textByID, curLabel)
				maxChars := 0
				if mc, mcErr := strconv.Atoi(attr(n, "maxlength")); mcErr == nil && mc > 0 {
					maxChars = mc
				}
				var opts []string
				if n.Data == "select" {
					opts = collectSelectOptions(n)
				}
				idx++
				fid := id
				if fid == "" {
					fid = fmt.Sprintf("f_%d", idx)
				}
				ll := strings.ToLower(label + " " + name)
				if strings.Contains(ll, "cover letter") || strings.Contains(ll, "cover_letter") {
					hasCL = true
				}
				fields = append(fields, domain.FormField{
					ID:        fid,
					Name:      name,
					Label:     label,
					InputType: inType,
					Required:  req,
					MaxChars:  maxChars,
					Options:   opts,
				})
				return
			}
			if strings.EqualFold(attr(n, "role"), "combobox") || strings.EqualFold(attr(n, "contenteditable"), "true") {
				id := attr(n, "id")
				name := attr(n, "name")
				label := resolveLabel(n, id, labelsByFor, textByID, curLabel)
				req := strings.EqualFold(attr(n, "aria-required"), "true")
				inType := "text"
				if strings.EqualFold(attr(n, "role"), "combobox") {
					inType = "combobox"
				}
				idx++
				fid := id
				if fid == "" {
					fid = fmt.Sprintf("f_%d", idx)
				}
				fields = append(fields, domain.FormField{
					ID:        fid,
					Name:      name,
					Label:     label,
					InputType: inType,
					Required:  req,
				})
				return
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c, curLabel, curFieldset)
			}
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, parentLabel, fieldsetLabel)
		}
	}
	walk(doc, "", "")
	return fields, strings.TrimSpace(visibleBuf.String()), hasCL
}

// ParseSPAXHRJSON extracts field definitions from common Ashby/Workday/SPA JSON payloads.
func ParseSPAXHRJSON(data []byte) ([]domain.FormField, bool) {
	var root any
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, false
	}
	var fields []domain.FormField
	hasCL := false
	seen := make(map[string]struct{})
	var visit func(any)
	visit = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			label := firstString(x, "title", "label", "question", "displayName")
			name := firstString(x, "path", "name", "fieldName", "id")
			fType := firstString(x, "type", "fieldType", "inputType")
			_, hasReq := x["isRequired"]
			_, hasReq2 := x["required"]
			_, hasOpts := x["selectableValues"]
			_, hasOpts2 := x["options"]
			_, hasOpts3 := x["choices"]
			_, hasFieldType := x["fieldType"]
			_, hasInputType := x["inputType"]
			_, hasPath := x["path"]
			hasFormCue := hasReq || hasReq2 || hasOpts || hasOpts2 || hasOpts3 || hasFieldType || hasInputType || hasPath
			if label != "" && fType != "" && looksLikeFieldType(fType) && hasFormCue {
				key := strings.ToLower(name + "|" + label)
				if _, dup := seen[key]; !dup {
					seen[key] = struct{}{}
					req := false
					if v, ok := x["isRequired"].(bool); ok {
						req = v
					} else if v, ok := x["required"].(bool); ok {
						req = v
					}
					var opts []string
					for _, optKey := range []string{"selectableValues", "options", "values", "choices"} {
						rawVals, ok := x[optKey].([]any)
						if !ok || len(rawVals) == 0 {
							continue
						}
						for _, rv := range rawVals {
							switch item := rv.(type) {
							case string:
								if strings.TrimSpace(item) != "" {
									opts = append(opts, strings.TrimSpace(item))
								}
							case map[string]any:
								if l := firstString(item, "label", "title", "name", "value"); l != "" {
									opts = append(opts, l)
								}
							}
						}
						if len(opts) > 0 {
							break
						}
					}
					ll := strings.ToLower(label + " " + name)
					if strings.Contains(ll, "cover letter") || strings.Contains(ll, "cover_letter") {
						hasCL = true
					}
					fid := name
					if fid == "" {
						fid = fmt.Sprintf("xhr_%d", len(fields)+1)
					}
					fields = append(fields, domain.FormField{
						ID:        fid,
						Name:      name,
						Label:     label,
						InputType: normalizeSPAType(fType),
						Required:  req,
						Options:   opts,
					})
				}
			}
			for _, child := range x {
				visit(child)
			}
		case []any:
			for _, item := range x {
				visit(item)
			}
		}
	}
	visit(root)
	return fields, hasCL
}

var reSchemaSpace = regexp.MustCompile(`\s+`)

// ComputeSchemaHash builds a deterministic fingerprint of captured form fields.
func ComputeSchemaHash(fields []domain.FormField) string {
	var parts []string
	for _, f := range fields {
		parts = append(parts, strings.ToLower(f.Name+"|"+f.Label+"|"+f.InputType+"|"+strconv.FormatBool(f.Required)+"|"+strconv.Itoa(len(f.Options))))
	}
	joined := reSchemaSpace.ReplaceAllString(strings.Join(parts, ";"), " ")
	var h uint64 = 14695981039346656037
	for i := 0; i < len(joined); i++ {
		h ^= uint64(joined[i])
		h *= 1099511628211
	}
	return fmt.Sprintf("%016x", h)
}

func findLegendText(fieldset *html.Node) string {
	for c := fieldset.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && c.Data == "legend" {
			return cleanText(nodeText(c))
		}
	}
	return ""
}

func resolveLabel(n *html.Node, id string, labelsByFor, textByID map[string]string, parentLabel string) string {
	if id != "" {
		if l := labelsByFor[id]; l != "" {
			return l
		}
	}
	if al := cleanText(attr(n, "aria-label")); al != "" {
		return al
	}
	if alb := strings.Fields(attr(n, "aria-labelledby")); len(alb) > 0 {
		var parts []string
		for _, ref := range alb {
			if t := textByID[ref]; t != "" {
				parts = append(parts, t)
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, " ")
		}
	}
	if parentLabel != "" {
		return parentLabel
	}
	if ph := cleanText(attr(n, "placeholder")); ph != "" {
		return ph
	}
	return cleanText(attr(n, "name"))
}

func collectSelectOptions(sel *html.Node) []string {
	var opts []string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "option" {
			t := cleanText(optionText(n))
			if t != "" {
				opts = append(opts, t)
			}
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(sel)
	return opts
}

func optionText(n *html.Node) string {
	var sb strings.Builder
	var walk func(*html.Node)
	walk = func(cur *html.Node) {
		if cur.Type == html.ElementNode && (cur.Data == "script" || cur.Data == "style") {
			return
		}
		if cur.Type == html.TextNode {
			sb.WriteString(cur.Data)
			sb.WriteByte(' ')
		}
		for c := cur.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return sb.String()
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return a.Val
		}
	}
	return ""
}

func hasAttr(n *html.Node, key string) bool {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return true
		}
	}
	return false
}

func nodeText(n *html.Node) string {
	var sb strings.Builder
	var walk func(*html.Node)
	walk = func(cur *html.Node) {
		if cur.Type == html.ElementNode && (cur.Data == "select" || cur.Data == "option" || cur.Data == "script" || cur.Data == "style") {
			return
		}
		if cur.Type == html.TextNode {
			sb.WriteString(cur.Data)
			sb.WriteByte(' ')
		}
		for c := cur.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return sb.String()
}

func cleanText(s string) string {
	return strings.TrimSpace(strings.Join(strings.Fields(s), " "))
}

func fieldLabels(fields []domain.FormField) []string {
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		out = append(out, f.Label)
	}
	return out
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func looksLikeFieldType(t string) bool {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "string", "longtext", "email", "file", "boolean", "valueselect", "multiselect", "number", "date", "text", "textarea", "select", "checkbox":
		return true
	default:
		return false
	}
}

func normalizeSPAType(t string) string {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "longtext", "textarea":
		return "textarea"
	case "valueselect", "select":
		return "select"
	case "boolean", "checkbox":
		return "checkbox"
	case "file":
		return "file"
	case "email":
		return "email"
	default:
		return "text"
	}
}

func httpGetBytes(ctx context.Context, hc *http.Client, rawURL string) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("form get request: %w", err)
	}
	req.Header.Set("User-Agent", "JobMate/0.1 (+local-form-inspect)")
	resp, err := hc.Do(req)
	if err != nil {
		return nil, 0, domain.NewError(domain.ErrKindTransport, "form.httpGet", "request failed", err)
	}
	if resp == nil {
		return nil, 0, domain.NewError(domain.ErrKindTransport, "form.httpGet", "nil response", nil)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			return
		}
	}()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFormBodyBytes))
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("form read body: %w", err)
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
		return body, resp.StatusCode, fmt.Errorf("form http get: %w", netguard.StatusError("form.httpGet", rawURL, resp, time.Now().UTC()))
	}
	return body, resp.StatusCode, nil
}

func finalizeCapturability(res CaptureResult) domain.Capturability {
	switch {
	case res.HasAntiBotGate:
		return domain.CapturabilityBlockedBot
	case res.HasAuthGate:
		return domain.CapturabilityAuthRequired
	case len(res.Schema.Fields) > 0:
		return domain.CapturabilityFull
	default:
		return domain.CapturabilityBlockedSPA
	}
}
