package qa

import (
	"context"
	"fmt"

	"github.com/pya-h/JobMate/internal/browser/cdp"
	"github.com/pya-h/JobMate/internal/config"
)

const (
	baseFontRefPt     = 9.1
	maxBalancePasses  = 5
	underfillRatio    = 0.72
	maxTrimIterations = 4
)

type BalanceResult struct {
	PDFBytes   []byte
	ScaleUsed  float64
	Passes     int
	Trimmed    int
	VerifyInfo PDFVerification
}

// BalanceAndRenderPDF binary-searches CSS --scale within [FontPtMin, FontPtMax]
// bounds via CDP print-media height measurement (zero AI tokens), then confirms
// exact page count natively with pdfcpu. trimBullet is invoked only if the
// smallest readable scale still overflows maxPages.
func BalanceAndRenderPDF(
	ctx context.Context,
	engine cdp.PrintEngine,
	cfg config.ResumeConfig,
	fullName string,
	renderHTML func(scale float64) (string, error),
	trimBullet func() bool,
) (BalanceResult, error) {
	if engine == nil {
		return BalanceResult{}, fmt.Errorf("nil print engine")
	}
	minPt := cfg.FontPtMin
	if minPt <= 0 {
		minPt = 8.6
	}
	maxPt := cfg.FontPtMax
	if maxPt <= minPt {
		maxPt = 9.5
	}
	maxPages := cfg.MaxPages
	if maxPages <= 0 {
		maxPages = 1
	}

	minScale := minPt / baseFontRefPt
	maxScale := maxPt / baseFontRefPt
	if maxScale < minScale {
		maxScale = minScale
	}

	var res BalanceResult
	for trimTry := 0; trimTry <= maxTrimIterations; trimTry++ {
		scale := 1.0
		if scale < minScale {
			scale = minScale
		}
		if scale > maxScale {
			scale = maxScale
		}
		htmlStr, err := renderHTML(scale)
		if err != nil {
			return BalanceResult{}, fmt.Errorf("render html for balance: %w", err)
		}
		contentPx, pagePx, err := engine.MeasurePrintHeight(ctx, htmlStr, scale)
		if err != nil {
			return BalanceResult{}, fmt.Errorf("measure initial print height: %w", err)
		}
		res.Passes++

		targetMax := pagePx * float64(maxPages)
		switch {
		case contentPx > targetMax:
			lo, hi := minScale, scale
			best := minScale
			for pass := 0; pass < maxBalancePasses; pass++ {
				mid := (lo + hi) / 2.0
				h, _, mErr := engine.MeasurePrintHeight(ctx, htmlStr, mid)
				if mErr != nil {
					return BalanceResult{}, fmt.Errorf("measure print height during scale-down: %w", mErr)
				}
				res.Passes++
				if h <= targetMax {
					best = mid
					lo = mid
				} else {
					hi = mid
				}
			}
			scale = best
		case maxPages == 1 && contentPx < pagePx*underfillRatio:
			lo, hi := scale, maxScale
			best := scale
			for pass := 0; pass < maxBalancePasses; pass++ {
				mid := (lo + hi) / 2.0
				h, _, mErr := engine.MeasurePrintHeight(ctx, htmlStr, mid)
				if mErr != nil {
					return BalanceResult{}, fmt.Errorf("measure print height during scale-up: %w", mErr)
				}
				res.Passes++
				if h <= targetMax {
					best = mid
					lo = mid
				} else {
					hi = mid
				}
			}
			scale = best
		}

		finalHTML, err := renderHTML(scale)
		if err != nil {
			return BalanceResult{}, fmt.Errorf("render final html: %w", err)
		}
		pdfBytes, err := engine.RenderPDF(ctx, finalHTML, scale)
		if err != nil {
			return BalanceResult{}, fmt.Errorf("render pdf: %w", err)
		}
		ver := VerifyPDF(ctx, pdfBytes, maxPages, fullName)
		if !ver.Valid {
			return BalanceResult{PDFBytes: pdfBytes, ScaleUsed: scale, Passes: res.Passes, Trimmed: res.Trimmed, VerifyInfo: ver},
				fmt.Errorf("rendered PDF failed validation: %v", ver.Issues)
		}
		res.PDFBytes = pdfBytes
		res.ScaleUsed = scale
		res.VerifyInfo = ver

		if ver.PageCount <= maxPages || trimBullet == nil || !trimBullet() {
			return res, nil
		}
		res.Trimmed++
	}
	return res, nil
}
