package compute

import (
	"strings"
	"sync"

	py3langid "github.com/markusmobius/go-py3langid"
)

// LangResult reports detected ISO 639-1 language code and calibrated probability.
type LangResult struct {
	Language   string  `json:"language"`
	Confidence float64 `json:"confidence"`
}

// LanguageDetector performs fast zero-token local JD language detection via
// pure-Go py3langid (139 languages, CGO_ENABLED=0).
type LanguageDetector struct {
	once sync.Once
	id   *py3langid.Identifier
	err  error
}

// NewLanguageDetector constructs a lazy-initialized LanguageDetector.
func NewLanguageDetector() *LanguageDetector {
	return &LanguageDetector{}
}

// Detect identifies the dominant language of text. Short inputs (< 24 chars)
// return "und" with 0 confidence.
func (d *LanguageDetector) Detect(text string) LangResult {
	s := strings.TrimSpace(text)
	if len(s) < 24 {
		return LangResult{Language: "und", Confidence: 0}
	}
	d.once.Do(func() {
		d.id, d.err = py3langid.NewDefaultIdentifier(
			py3langid.WithNormalizedProbabilities(),
			py3langid.WithMinConfidence(0.55),
		)
	})
	if d.err != nil || d.id == nil {
		return LangResult{Language: "und", Confidence: 0}
	}
	res, err := d.id.IdentifyString(s)
	if err != nil {
		return LangResult{Language: "und", Confidence: 0}
	}
	return LangResult{
		Language:   strings.ToLower(res.Language),
		Confidence: res.Score,
	}
}
