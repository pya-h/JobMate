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
	AntiBotTriggered    bool   `json:"anti_bot_triggered,omitempty"`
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
	defer closePageSafely(ctx, page)

	if err := page.Navigate(applyURL); err != nil {
		return SubmitResult{}, domain.NewError(domain.ErrKindTransport, "cdp.SubmitForm", "navigate", err)
	}
	if err := page.WaitLoad(); err != nil {
		_ = err
	}
	if err := page.WaitStable(250 * time.Millisecond); err != nil {
		_ = err
	}

	const jsHelpers = `
		function findControl(sel) {
			if (!sel) return null;
			if (sel.startsWith('#') && !/[\s\[.:>,+]/.test(sel.slice(1))) {
				const byId = document.getElementById(sel.slice(1));
				if (byId) return byId;
			}
			try { return document.querySelector(sel); } catch (_) { return null; }
		}
	`

	// Populate non-file controls via native setter + input/change/blur events so
	// React/Vue controlled state stays synchronized with DOM text.
	var firstFormSelector string
	for _, f := range fields {
		if f.InputType == "file" {
			if f.Value == "" {
				continue
			}
			sel := resolveSelector(f)
			elPage := page
			if !f.Required {
				elPage = page.Timeout(1 * time.Second)
			}
			el, elErr := elPage.Element(sel)
			if elErr != nil {
				if f.Required {
					return SubmitResult{AssertionError: fmt.Sprintf("required file input %q not found", f.Label)}, nil
				}
				continue
			}
			if setErr := el.SetFiles([]string{f.Value}); setErr != nil && f.Required {
				return SubmitResult{AssertionError: fmt.Sprintf("set file input %q failed: %v", f.Label, setErr)}, nil
			}
			if firstFormSelector == "" {
				firstFormSelector = sel
			}
			continue
		}
		if f.Value == "" {
			continue
		}
		sel := resolveSelector(f)
		payload, mErr := json.Marshal(struct {
			Selector  string `json:"selector"`
			Name      string `json:"name"`
			Value     string `json:"value"`
			InputType string `json:"inputType"`
		}{Selector: sel, Name: f.Name, Value: f.Value, InputType: f.InputType})
		if mErr != nil {
			return SubmitResult{}, fmt.Errorf("marshal submit field: %w", mErr)
		}
		js := `() => {` + jsHelpers + `
			const cfg = ` + string(payload) + `;
			if (cfg.inputType === 'radio' && cfg.name) {
				const radios = Array.from(document.querySelectorAll('input[type="radio"]')).filter(r => r.name === cfg.name);
				if (radios.length === 0) return { ok: false, reason: 'missing' };
				const want = cfg.value.toLowerCase();
				let picked = null;
				for (const r of radios) {
					const lbl = r.id ? document.querySelector('label[for="' + CSS.escape(r.id) + '"]') : r.closest('label');
					const lblText = lbl ? lbl.textContent.trim().toLowerCase() : '';
					if (r.value.toLowerCase() === want || lblText === want) {
						picked = r;
						break;
					}
				}
				if (!picked) return { ok: false, reason: 'radio option not found' };
				picked.checked = true;
				picked.dispatchEvent(new Event('input', { bubbles: true }));
				picked.dispatchEvent(new Event('change', { bubbles: true }));
				picked.dispatchEvent(new Event('blur', { bubbles: true }));
				return { ok: true };
			}
			const el = findControl(cfg.selector);
			if (!el) return { ok: false, reason: 'missing' };
			if (cfg.inputType === 'checkbox') {
				const want = cfg.value === 'true' || cfg.value === '1';
				el.checked = want;
			} else if (el.tagName === 'SELECT') {
				const norm = (s) => (s || '').replace(/\s+/g, ' ').trim().toLowerCase();
				const want = norm(cfg.value);
				let found = false;
				for (const opt of el.options) {
					if (norm(opt.value) === want || norm(opt.text) === want) {
						el.value = opt.value;
						found = true;
						break;
					}
				}
				if (!found) return { ok: false, reason: 'option not found' };
			} else {
				const prev = el.value;
				const proto = el.tagName === 'TEXTAREA' ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
				const desc = Object.getOwnPropertyDescriptor(proto, 'value');
				if (desc && desc.set) {
					desc.set.call(el, cfg.value);
				} else {
					el.value = cfg.value;
				}
				if (el._valueTracker && typeof el._valueTracker.setValue === 'function') {
					el._valueTracker.setValue(prev);
				}
			}
			el.dispatchEvent(new Event('input', { bubbles: true }));
			el.dispatchEvent(new Event('change', { bubbles: true }));
			el.dispatchEvent(new Event('blur', { bubbles: true }));
			return { ok: true };
		}`
		res, evalErr := page.Eval(js)
		if evalErr != nil {
			if f.Required {
				return SubmitResult{AssertionError: fmt.Sprintf("fill %q failed: %v", f.Label, evalErr)}, nil
			}
			continue
		}
		if f.Required && !res.Value.Get("ok").Bool() {
			return SubmitResult{AssertionError: fmt.Sprintf("fill %q failed: %s", f.Label, res.Value.Get("reason").Str())}, nil
		}
		if firstFormSelector == "" {
			if f.InputType == "radio" && f.Name != "" {
				firstFormSelector = fmt.Sprintf(`[name="%s"]`, escapeCSSString(f.Name))
			} else {
				firstFormSelector = sel
			}
		}
	}

	// Pre-submit assertion check: confirm required DOM values (including files and radios) remain intact and valid.
	var reqChecks []SubmitField
	for _, f := range fields {
		if f.Required && f.Value != "" {
			reqChecks = append(reqChecks, f)
		}
	}
	if len(reqChecks) > 0 {
		rawChecks, mErr := json.Marshal(reqChecks)
		if mErr != nil {
			return SubmitResult{}, fmt.Errorf("marshal required checks: %w", mErr)
		}
		assertJS := `() => {` + jsHelpers + `
			const checks = ` + string(rawChecks) + `;
			for (const c of checks) {
				if (c.input_type === 'radio' && c.name) {
					const radios = Array.from(document.querySelectorAll('input[type="radio"]')).filter(r => r.name === c.name);
					if (radios.length === 0) return 'missing required radio group: ' + (c.label || c.name);
					if (!radios.some(r => r.checked)) return 'unchecked required radio group: ' + (c.label || c.name);
					continue;
				}
				const sel = c.selector || (c.name ? '[name="' + CSS.escape(c.name) + '"]' : '');
				if (!sel) continue;
				const el = findControl(sel);
				if (!el) return 'missing required element: ' + (c.label || sel);
				if (el.getAttribute('aria-invalid') === 'true' || (typeof el.checkValidity === 'function' && !el.checkValidity())) return 'invalid element: ' + (c.label || sel);
				if (c.input_type === 'file') {
					if (!el.files || el.files.length === 0) return 'missing required file: ' + (c.label || sel);
				} else if (c.input_type === 'checkbox') {
					const want = c.value === 'true' || c.value === '1';
					if (el.checked !== want) return 'checkbox mismatch: ' + (c.label || sel);
				} else if (el.tagName === 'SELECT') {
					const norm = (s) => (s || '').replace(/\s+/g, ' ').trim().toLowerCase();
					const want = norm(c.value);
					const opt = el.selectedOptions && el.selectedOptions[0];
					const curVal = norm(el.value);
					const curTxt = opt ? norm(opt.text) : '';
					if (!curVal || (curVal !== want && curTxt !== want)) return 'select value mismatch: ' + (c.label || sel);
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

	// Snapshot body text before click so confirmation checks match newly-appeared cues only.
	preClickLower := ""
	if preRes, pErr := page.Eval(`() => (document.body && document.body.innerText) ? document.body.innerText : ''`); pErr == nil {
		preClickLower = strings.ToLower(preRes.Value.Str())
	}

	// Scope submit click to the form containing the first filled control to avoid
	// triggering header/navigation search forms.
	selJSON, mErr := json.Marshal(firstFormSelector)
	if mErr != nil {
		return SubmitResult{}, fmt.Errorf("marshal form selector: %w", mErr)
	}
	clickRes, err := page.Eval(`() => {` + jsHelpers + `
		const firstSel = ` + string(selJSON) + `;
		const firstEl = findControl(firstSel);
		const targetForm = firstEl ? firstEl.closest('form') : null;
		const scope = targetForm || document;
		const isEnabled = (b) => b && !b.disabled && b.getAttribute('aria-disabled') !== 'true';
		const explicit = Array.from(scope.querySelectorAll('button[type="submit"], input[type="submit"]')).find(isEnabled) || null;
		let btn = explicit;
		if (!btn) {
			const cands = Array.from(scope.querySelectorAll('button:not([type="button"]):not([type="reset"])')).filter(isEnabled);
			btn = cands.find(b => /submit|apply|send/i.test((b.textContent || '').trim())) || null;
		}
		if (!btn && !targetForm) {
			btn = Array.from(document.querySelectorAll('button[type="submit"], input[type="submit"]')).find(isEnabled) || null;
		}
		if (!btn) return false;
		btn.click();
		return true;
	}`)
	if err != nil || !clickRes.Value.Bool() {
		return SubmitResult{AssertionError: "submit button not found"}, nil
	}

	// Poll up to 8s (context-aware) for SPA or navigation confirmation states.
	var (
		finalURL = applyURL
		bodyText string
		lower    string
		lowerURL string
		invalid  string
	)
	preLowerURL := strings.ToLower(applyURL)
	deadline := time.Now().Add(8 * time.Second)
	for {
		select {
		case <-opCtx.Done():
			return SubmitResult{}, fmt.Errorf("wait after submit: %w", opCtx.Err())
		case <-time.After(250 * time.Millisecond):
		}
		if wErr := page.WaitLoad(); wErr != nil {
			_ = wErr
		}
		finalURL = applyURL
		if info, infoErr := page.Info(); infoErr == nil && info != nil && info.URL != "" {
			finalURL = info.URL
		}
		bodyText = ""
		if txtRes, tErr := page.Eval(`() => (document.body && document.body.innerText) ? document.body.innerText : ''`); tErr == nil {
			bodyText = txtRes.Value.Str()
		}
		lower = strings.ToLower(bodyText)
		lowerURL = strings.ToLower(finalURL)
		if invRes, iErr := page.Eval(`() => { const el = document.querySelector('[aria-invalid="true"]'); return el ? (el.getAttribute('aria-label') || el.name || el.id || 'invalid field') : ''; }`); iErr == nil {
			invalid = strings.TrimSpace(invRes.Value.Str())
		}
		if isEmailCodeState(lower) || isAntiBotSubmitState(lower) || isNegativeSubmitState(lowerURL, lower) || isNewConfirmedSubmitState(preLowerURL, lowerURL, preClickLower, lower) {
			break
		}
		if !time.Now().Before(deadline) {
			break
		}
	}

	var pngBytes []byte
	if shot, shotErr := page.Screenshot(true, &proto.PageCaptureScreenshot{Format: proto.PageCaptureScreenshotFormatPng}); shotErr == nil {
		pngBytes = shot
	}

	if isEmailCodeState(lower) {
		return SubmitResult{
			Submitted:           false,
			ConfirmationURL:     finalURL,
			EmailCodeRequired:   true,
			ConfirmationMessage: "email verification code requested after submit",
			ReceiptPNG:          pngBytes,
		}, nil
	}

	if isAntiBotSubmitState(lower) {
		return SubmitResult{
			Submitted:           false,
			ConfirmationURL:     finalURL,
			AntiBotTriggered:    true,
			ConfirmationMessage: "anti-bot verification required after submit",
			AssertionError:      "captcha or human verification challenge appeared after submit",
			ReceiptPNG:          pngBytes,
		}, nil
	}

	confirmed := !isNegativeSubmitState(lowerURL, lower) && isNewConfirmedSubmitState(preLowerURL, lowerURL, preClickLower, lower)

	msg := strings.TrimSpace(bodyText)
	if len([]rune(msg)) > 200 {
		msg = string([]rune(msg)[:200]) + "..."
	}
	if !confirmed {
		errMsg := "no confirmation state observed after submit click"
		if invalid != "" {
			errMsg = fmt.Sprintf("validation error after submit click: %s", invalid)
		}
		return SubmitResult{
			Submitted:           false,
			ConfirmationURL:     finalURL,
			ConfirmationMessage: msg,
			ReceiptPNG:          pngBytes,
			AssertionError:      errMsg,
		}, nil
	}
	return SubmitResult{
		Submitted:           true,
		ConfirmationURL:     finalURL,
		ConfirmationMessage: msg,
		ReceiptPNG:          pngBytes,
	}, nil
}

func isAntiBotSubmitState(lowerBody string) bool {
	return strings.Contains(lowerBody, "please complete the captcha") ||
		strings.Contains(lowerBody, "verify you are human") ||
		strings.Contains(lowerBody, "i am not a robot") ||
		strings.Contains(lowerBody, "cf-turnstile") ||
		strings.Contains(lowerBody, "challenges.cloudflare.com") ||
		strings.Contains(lowerBody, "recaptcha") ||
		strings.Contains(lowerBody, "hcaptcha")
}

func isNewConfirmedSubmitState(preLowerURL, lowerURL, preLowerBody, lowerBody string) bool {
	if lowerURL != preLowerURL && isConfirmedSubmitState(lowerURL, "") {
		return true
	}
	for _, cue := range []string{
		"thank you for applying",
		"thank you for your application",
		"application received",
		"application submitted",
		"successfully submitted",
		"thanks for applying",
	} {
		if strings.Contains(lowerBody, cue) && !strings.Contains(preLowerBody, cue) {
			return true
		}
	}
	if strings.Contains(lowerBody, "thank you") && !strings.Contains(preLowerBody, "thank you") {
		return true
	}
	return false
}

func isEmailCodeState(lowerBody string) bool {
	return strings.Contains(lowerBody, "verification code") ||
		strings.Contains(lowerBody, "security code") ||
		strings.Contains(lowerBody, "sent a code to your email")
}

func isNegativeSubmitState(lowerURL, lowerBody string) bool {
	return strings.Contains(lowerURL, "error") ||
		strings.Contains(lowerURL, "not-submitted") ||
		strings.Contains(lowerBody, "please complete the captcha") ||
		strings.Contains(lowerBody, "verify you are human") ||
		strings.Contains(lowerBody, "submission failed") ||
		strings.Contains(lowerBody, "not submitted")
}

func isConfirmedSubmitState(lowerURL, lowerBody string) bool {
	return strings.Contains(lowerURL, "confirm") ||
		strings.Contains(lowerURL, "thank") ||
		strings.Contains(lowerURL, "submitted") ||
		strings.Contains(lowerBody, "thank you for applying") ||
		strings.Contains(lowerBody, "thank you for your application") ||
		strings.Contains(lowerBody, "thank you") ||
		strings.Contains(lowerBody, "application received") ||
		strings.Contains(lowerBody, "application submitted") ||
		strings.Contains(lowerBody, "successfully submitted")
}

func resolveSelector(f SubmitField) string {
	if strings.TrimSpace(f.Selector) != "" {
		return f.Selector
	}
	if strings.TrimSpace(f.Name) != "" {
		return fmt.Sprintf(`[name="%s"]`, escapeCSSString(f.Name))
	}
	return ""
}

func escapeCSSString(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\a `, "\r", `\d `, "\f", `\c `)
	return r.Replace(s)
}

var _ FormSubmitter = (*CDPEngine)(nil)
