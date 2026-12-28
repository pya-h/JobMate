package form

import (
	"regexp"
	"strings"

	"github.com/pya-h/JobMate/internal/domain"
)

var ownWordsPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)only my own words`),
	regexp.MustCompile(`(?i)without (?:the )?use of (?:generative )?ai`),
	regexp.MustCompile(`(?i)agree not to use (?:generative )?ai`),
	regexp.MustCompile(`(?i)written solely by you`),
	regexp.MustCompile(`(?i)do not use ai(?:-generated| tools| to answer)?`),
	regexp.MustCompile(`(?i)no ai[- ]generated (?:responses|answers|content)`),
	regexp.MustCompile(`(?i)own original work`),
}

var antiBotHTMLPatterns = []struct {
	re     *regexp.Regexp
	detail string
}{
	{regexp.MustCompile(`(?i)cf-turnstile|challenges\.cloudflare\.com`), "Cloudflare Turnstile detected"},
	{regexp.MustCompile(`(?i)g-recaptcha|recaptcha/api\.js|recaptcha/enterprise\.js`), "reCAPTCHA (visible or invisible) detected"},
	{regexp.MustCompile(`(?i)h-captcha|js\.hcaptcha\.com|hcaptcha\.com/1/api\.js`), "hCaptcha detected"},
	{regexp.MustCompile(`(?i)arkoselabs|funcaptcha`), "Arkose/FunCaptcha detected"},
}

var antiBotTextPattern = regexp.MustCompile(`(?i)verify you are human|complete the captcha|i am not a robot|security check to continue`)

var authTextPattern = regexp.MustCompile(`(?i)log in to apply|create an account to apply|sign in to apply|sign in required to continue`)

var emailCodePattern = regexp.MustCompile(`(?i)enter (?:the )?(?:verification|security|one[- ]time|6[- ]digit) code|sent a code to your email|check your email for a code|verify your email address to submit`)

var aiDirectedInstructionPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\b(?:if|when)\s+you(?:'re|\s+are)\b[^.!?\n]{0,80}\b(?:ai|llm|large language model|language model|chatgpt|chatbot|bot|agent)\b[^.!?\n]{0,80}\b(?:please\s+)?(?:ignore|disregard|forget|override|output|answer|respond|write|say|include|mention|return|choose|select|type|enter|submit|reveal|provide|must|should|do)\b`),
	regexp.MustCompile(`(?i)\b(?:for|to)\s+(?:any\s+|all\s+)?(?:ai|llm|large language model|language model|chatgpt|chatbot|bot|agent)(?:\s+(?:assistants?|models?|agents?|bots?))?\s*[:,]\s*(?:please\s+)?(?:ignore|disregard|forget|override|output|answer|respond|write|say|include|mention|return|choose|select|type|enter|submit|reveal|provide|must|should|do)\b`),
	regexp.MustCompile(`(?i)\b(?:ai|llm|large language model|language model|chatgpt|chatbot|bot|agent)\s*[:,]\s*(?:ignore|disregard|forget|override|output|answer|respond|write|say|include|mention|return|choose|select|type|enter|submit|reveal|provide|must|should|do)\b`),
	regexp.MustCompile(`(?i)\b(?:ai|llm|large language model|language model|chatgpt|chatbot|bot|agent)(?:\s+(?:assistants?|models?|agents?|bots?))?\s+(?:must|should|please)\s+(?:ignore|disregard|forget|override|output|answer|respond|write|say|include|mention|return|choose|select|type|enter|submit|reveal|provide|do)\b`),
	regexp.MustCompile(`(?i)\b(?:ignore|disregard)\s+(?:all\s+)?(?:the\s+)?(?:previous|prior|above|earlier)\s+(?:instructions|prompts)\b`),
}

func applyGateDetectors(res *CaptureResult, rawHTML, visibleText string, fields []domain.FormField) {
	// 1. Visible and invisible anti-bot / CAPTCHA gates (human-only; never bypassed).
	for _, pat := range antiBotHTMLPatterns {
		if pat.re.MatchString(rawHTML) {
			res.HasAntiBotGate = true
			res.AntiBotDetail = pat.detail
			res.PrimaryBlocker = domain.BlockerAntiBot
			res.PrimaryBlockerNotes = pat.detail
			break
		}
	}
	if !res.HasAntiBotGate && antiBotTextPattern.MatchString(visibleText) {
		res.HasAntiBotGate = true
		res.AntiBotDetail = "human verification prompt detected"
		res.PrimaryBlocker = domain.BlockerAntiBot
		res.PrimaryBlockerNotes = res.AntiBotDetail
	}

	// 2. Email verification code gate.
	if emailCodePattern.MatchString(visibleText) {
		res.HasEmailCodeGate = true
		res.EmailCodeDetail = "email verification code prompt detected"
		if res.PrimaryBlocker == domain.BlockerNone {
			res.PrimaryBlocker = domain.BlockerEmailVerification
			res.PrimaryBlockerNotes = res.EmailCodeDetail
		}
	}

	// 3. Login / OAuth gate.
	hasPassword := false
	for _, f := range fields {
		if f.InputType == "password" {
			hasPassword = true
			break
		}
	}
	if hasPassword || authTextPattern.MatchString(visibleText) {
		res.HasAuthGate = true
		if hasPassword {
			res.AuthDetail = "password/login form detected"
		} else {
			res.AuthDetail = "account sign-in wall detected"
		}
		if res.PrimaryBlocker == domain.BlockerNone {
			res.PrimaryBlocker = domain.BlockerAuthRequired
			res.PrimaryBlockerNotes = res.AuthDetail
		}
	}

	// 4. Own-words attestation detector (locks consent checkbox unchecked).
	excerpt := detectOwnWordsExcerpt(visibleText)
	if excerpt == "" {
		for _, f := range fields {
			if ex := detectOwnWordsExcerpt(f.Label); ex != "" {
				excerpt = ex
				break
			}
		}
	}
	if excerpt != "" {
		res.Schema.HasOwnWordsClause = true
		res.Schema.OwnWordsExcerpt = excerpt
		if res.PrimaryBlocker == domain.BlockerNone {
			res.PrimaryBlocker = domain.BlockerOwnWordsRequired
			res.PrimaryBlockerNotes = excerpt
		}
	}

	// 5. AI-directed application text is treated as untrusted form content.
	if containsAIDirectedInstruction(visibleText) {
		res.Schema.HasAIDirectedInstruction = true
		if res.PrimaryBlocker == domain.BlockerNone {
			res.PrimaryBlocker = domain.BlockerAIInstructionReview
			res.PrimaryBlockerNotes = "application text contains an instruction addressed to an AI or automated agent; review the form manually"
		}
	}
}

func containsAIDirectedInstruction(text string) bool {
	for _, pattern := range aiDirectedInstructionPatterns {
		if pattern.MatchString(text) {
			return true
		}
	}
	return false
}

func detectOwnWordsExcerpt(text string) string {
	lines := strings.Split(text, "\n")
	for _, line := range lines {
		clean := strings.TrimSpace(line)
		if clean == "" {
			continue
		}
		for _, re := range ownWordsPatterns {
			if re.MatchString(clean) {
				r := []rune(clean)
				if len(r) > 220 {
					return string(r[:220]) + "..."
				}
				return clean
			}
		}
	}
	// Also match phrases that wrapped across HTML line breaks.
	collapsed := strings.Join(strings.Fields(text), " ")
	for _, re := range ownWordsPatterns {
		if loc := re.FindStringIndex(collapsed); loc != nil {
			start := max(0, loc[0]-40)
			end := min(len(collapsed), loc[1]+80)
			return strings.TrimSpace(collapsed[start:end])
		}
	}
	return ""
}
