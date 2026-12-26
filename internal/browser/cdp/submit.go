package cdp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/go-rod/rod/lib/proto"

	"github.com/pya-h/JobMate/internal/domain"
)

// SubmitField describes one form control value to fill via plain CDP.
type SubmitField struct {
	Selector  string `json:"selector"`
	Name      string `json:"name,omitempty"`
	Label     string `json:"label,omitempty"`
	InputType string `json:"input_type"`
	Required  bool   `json:"required"`
	Value     string `json:"value"`
}

// SubmitResult reports the outcome of a plain-CDP transactional submit attempt.
type SubmitResult struct {
	Submitted           bool   `json:"submitted"`
	ConfirmationURL     string `json:"confirmation_url,omitempty"`
	ConfirmationMessage string `json:"confirmation_message,omitempty"`
	EmailCodeRequired   bool   `json:"email_code_required"`
	ReceiptPNG          []byte `json:"-"`
	AssertionError      string `json:"assertion_error,omitempty"`
}

// FormSubmitter abstracts plain-CDP submission for deterministic testing.
type FormSubmitter interface {
	SubmitForm(ctx context.Context, applyURL string, fields []SubmitField) (SubmitResult, error)
}

// SubmitForm navigates to applyURL via plain CDP (zero stealth plugins),
// populates controls dispatching input/change/blur events, asserts required
// DOM values before click, clicks submit, checks confirmation or email-code
// prompts, and captures a full-page PNG receipt.
func (e *CDPEngine) SubmitForm(ctx context.Context, applyURL string, fields []SubmitField) (SubmitResult, error) {
	release, err := e.acquireTab(ctx)
	if err != nil {
		return SubmitResult{}, err
	}
	defer release()

	opCtx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()

	page, err := e.browser.Context(opCtx).Page(proto.TargetCreateTarget{URL: "about:blank"})
	if err != nil {
		return SubmitResult{}, domain.NewError(domain.ErrKindTransport, "cdp.SubmitForm", "create page", err)
	}
	defer func() {
		if cErr := page.Close(); cErr != nil {
			_ = cErr
		}
	}()

	if err := page.Navigate(applyURL); err != nil {
		return SubmitResult{}, domain.NewError(domain.ErrKindTransport, "cdp.SubmitForm", "navigate", err)
	}
	if err := page.WaitLoad(); err != nil {
		_ = err
	}
	if err := page.WaitStable(250 * time.Millisecond); err != nil {
		_ = err
	}

	// Populate non-file controls via native setter + input/change/blur events so
	// React/Vue controlled state stays synchronized with DOM text.
	for _, f := range fields {
		if f.InputType == "file" {
			if f.Value == "" {
				continue
			}
			el, elErr := page.Element(resolveSelector(f))
			if elErr != nil {
				if f.Required {
					return SubmitResult{AssertionError: fmt.Sprintf("required file input %q not found", f.Label)}, nil
				}
				continue
			}
			if setErr := el.SetFiles([]string{f.Value}); setErr != nil && f.Required {
				return SubmitResult{AssertionError: fmt.Sprintf("set file input %q failed: %v", f.Label, setErr)}, nil
			}
			continue
		}
		if f.Value == "" {
			continue
		}
		sel := resolveSelector(f)
		payload, mErr := json.Marshal(struct {
			Selector  string `json:"selector"`
			Value     string `json:"value"`
			InputType string `json:"inputType"`
		}{Selector: sel, Value: f.Value, InputType: f.InputType})
		if mErr != nil {
			return SubmitResult{}, fmt.Errorf("marshal submit field: %w", mErr)
		}
		js := `() => {
			const cfg = ` + string(payload) + `;
			const el = document.querySelector(cfg.selector);
			if (!el) return { ok: false, reason: 'missing' };
			if (cfg.inputType === 'checkbox') {
				const want = cfg.value === 'true' || cfg.value === '1';
				el.checked = want;
			} else if (el.tagName === 'SELECT') {
				const lower = cfg.value.toLowerCase();
				let found = false;
				for (const opt of el.options) {
					if (opt.value.toLowerCase() === lower || opt.text.trim().toLowerCase() === lower) {
						el.value = opt.value;
						found = true;
						break;
					}
				}
				if (!found) el.value = cfg.value;
			} else {
				const proto = el.tagName === 'TEXTAREA' ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
				const desc = Object.getOwnPropertyDescriptor(proto, 'value');
				if (desc && desc.set) {
					desc.set.call(el, cfg.value);
				} else {
					el.value = cfg.value;
				}
			}
			el.dispatchEvent(new Event('input', { bubbles: true }));
			el.dispatchEvent(new Event('change', { bubbles: true }));
			el.dispatchEvent(new Event('blur', { bubbles: true }));
			return { ok: true };
		}`
		if _, evalErr := page.Eval(js); evalErr != nil && f.Required {
			return SubmitResult{AssertionError: fmt.Sprintf("fill %q failed: %v", f.Label, evalErr)}, nil
		}
	}

	// Pre-submit assertion check: confirm required DOM values remain intact and valid.
	var reqChecks []SubmitField
	for _, f := range fields {
		if f.Required && f.InputType != "file" && f.Value != "" {
			reqChecks = append(reqChecks, f)
		}
	}
	if len(reqChecks) > 0 {
		rawChecks, mErr := json.Marshal(reqChecks)
		if mErr != nil {
			return SubmitResult{}, fmt.Errorf("marshal required checks: %w", mErr)
		}
		assertJS := `() => {
			const checks = ` + string(rawChecks) + `;
			for (const c of checks) {
				const sel = c.selector || (c.name ? '[name="' + c.name + '"]' : '');
				if (!sel) continue;
				const el = document.querySelector(sel);
				if (!el) return 'missing required element: ' + (c.label || sel);
				if (el.getAttribute('aria-invalid') === 'true') return 'invalid element: ' + (c.label || sel);
				if (c.input_type === 'checkbox') {
					const want = c.value === 'true' || c.value === '1';
					if (el.checked !== want) return 'checkbox mismatch: ' + (c.label || sel);
				} else if (!el.value || el.value.trim() === '') {
					return 'empty required value: ' + (c.label || sel);
				}
			}
			return '';
		}`
		checkRes, evalErr := page.Eval(assertJS)
		if evalErr != nil {
			return SubmitResult{AssertionError: "pre-submit assertion eval failed: " + evalErr.Error()}, nil
		}
		if msg := strings.TrimSpace(checkRes.Value.Str()); msg != "" {
			return SubmitResult{AssertionError: msg}, nil
		}
	}

	// Click submit button.
	clickRes, err := page.Eval(`() => {
		const btn = document.querySelector('button[type="submit"], input[type="submit"], form button:not([type="button"])');
		if (!btn) return false;
		btn.click();
		return true;
	}`)
	if err != nil || !clickRes.Value.Bool() {
		return SubmitResult{AssertionError: "submit button not found"}, nil
	}

	// Wait briefly for navigation or DOM confirmation state.
	time.Sleep(400 * time.Millisecond)
	if wErr := page.WaitLoad(); wErr != nil {
		_ = wErr
	}

	finalURL := applyURL
	if info, infoErr := page.Info(); infoErr == nil && info != nil && info.URL != "" {
		finalURL = info.URL
	}
	bodyText := ""
	if txtRes, tErr := page.Eval(`() => (document.body && document.body.innerText) ? document.body.innerText : ''`); tErr == nil {
		bodyText = txtRes.Value.Str()
	}

	var pngBytes []byte
	if shot, shotErr := page.Screenshot(true, &proto.PageCaptureScreenshot{Format: proto.PageCaptureScreenshotFormatPng}); shotErr == nil {
		pngBytes = shot
	}

	lower := strings.ToLower(bodyText)
	if strings.Contains(lower, "verification code") || strings.Contains(lower, "security code") || strings.Contains(lower, "sent a code to your email") {
		return SubmitResult{
			Submitted:           false,
			ConfirmationURL:     finalURL,
			EmailCodeRequired:   true,
			ConfirmationMessage: "email verification code requested after submit",
			ReceiptPNG:          pngBytes,
		}, nil
	}

	lowerURL := strings.ToLower(finalURL)
	confirmed := strings.Contains(lowerURL, "confirm") ||
		strings.Contains(lowerURL, "thank") ||
		strings.Contains(lowerURL, "submitted") ||
		strings.Contains(lower, "thank you") ||
		strings.Contains(lower, "application received") ||
		strings.Contains(lower, "application submitted") ||
		strings.Contains(lower, "successfully submitted")

	msg := strings.TrimSpace(bodyText)
	if len([]rune(msg)) > 200 {
		msg = string([]rune(msg)[:200]) + "..."
	}
	if !confirmed {
		return SubmitResult{
			Submitted:           false,
			ConfirmationURL:     finalURL,
			ConfirmationMessage: msg,
			ReceiptPNG:          pngBytes,
			AssertionError:      "no confirmation state observed after submit click",
		}, nil
	}
	return SubmitResult{
		Submitted:           true,
		ConfirmationURL:     finalURL,
		ConfirmationMessage: msg,
		ReceiptPNG:          pngBytes,
	}, nil
}

func resolveSelector(f SubmitField) string {
	if strings.TrimSpace(f.Selector) != "" {
		return f.Selector
	}
	if strings.TrimSpace(f.Name) != "" {
		return fmt.Sprintf(`[name="%s"]`, strings.ReplaceAll(f.Name, `"`, `\"`))
	}
	return ""
}

var _ FormSubmitter = (*CDPEngine)(nil)
