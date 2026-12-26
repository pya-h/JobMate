// Package cdp provides a plain Chrome DevTools Protocol wrapper built on
// go-rod for print-media height measurement and A4 PDF rendering.
// Stealth plugins and fingerprint spoofing are intentionally excluded.
package cdp

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/proto"

	"github.com/pya-h/JobMate/internal/domain"
)

const (
	// A4 paper dimensions in inches (210 x 297 mm).
	a4WidthInches  = 8.27
	a4HeightInches = 11.69
	cssPxPerInch   = 96.0
	defaultMaxTabs = 2
	defaultTimeout = 30 * time.Second
)

// PrintEngine abstracts print-media layout measurement and PDF printing so QA
// balancer tests can run deterministically without launching a browser.
type PrintEngine interface {
	MeasurePrintHeight(ctx context.Context, html string, scale float64) (contentPx, pagePx float64, err error)
	RenderPDF(ctx context.Context, html string, scale float64) ([]byte, error)
	Close() error
}

type Options struct {
	ChromiumPath string
	Headless     bool
	MaxTabs      int
	Timeout      time.Duration
}

type CDPEngine struct {
	browser  *rod.Browser
	launcher *launcher.Launcher
	sem      chan struct{}
	timeout  time.Duration
}

// ResolveBrowserBinary finds an executable Chromium/Chrome binary while
// rejecting broken or unmounted symlinks.
func ResolveBrowserBinary(configured string) (string, bool) {
	candidates := []string{
		strings.TrimSpace(configured),
		strings.TrimSpace(os.Getenv("JOBMATE_CHROMIUM_PATH")),
	}
	if found, ok := launcher.LookPath(); ok {
		candidates = append(candidates, found)
	}
	candidates = append(candidates,
		"/opt/google/chrome/google-chrome",
		"/usr/bin/google-chrome-stable",
		"/usr/bin/google-chrome",
		"/usr/bin/chromium",
		"/usr/bin/chromium-browser",
	)
	for _, path := range candidates {
		if path == "" {
			continue
		}
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			if abs, absErr := filepath.Abs(path); absErr == nil {
				return abs, true
			}
			return path, true
		}
	}
	return "", false
}

// Open launches a plain-CDP headless Chromium instance without stealth plugins.
func Open(ctx context.Context, opts Options) (*CDPEngine, error) {
	bin, ok := ResolveBrowserBinary(opts.ChromiumPath)
	if !ok {
		return nil, domain.NewError(domain.ErrKindNotFound, "cdp.Open", "no working Chromium/Chrome binary found", domain.ErrNotFound)
	}
	maxTabs := opts.MaxTabs
	if maxTabs <= 0 {
		maxTabs = defaultMaxTabs
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}

	l := launcher.New().
		Bin(bin).
		Headless(opts.Headless).
		Set("disable-gpu").
		Set("no-first-run").
		Set("no-default-browser-check")
	if os.Geteuid() == 0 {
		l = l.NoSandbox(true)
	}

	wsURL, err := l.Context(ctx).Launch()
	if err != nil {
		l.Kill()
		l.Cleanup()
		return nil, domain.NewError(domain.ErrKindTransport, "cdp.Open", "launch browser", err)
	}

	browser := rod.New().ControlURL(wsURL).Context(ctx)
	if err := browser.Connect(); err != nil {
		l.Kill()
		l.Cleanup()
		return nil, domain.NewError(domain.ErrKindTransport, "cdp.Open", "connect CDP", err)
	}

	return &CDPEngine{
		browser:  browser,
		launcher: l,
		sem:      make(chan struct{}, maxTabs),
		timeout:  timeout,
	}, nil
}

func (e *CDPEngine) acquireTab(ctx context.Context) (func(), error) {
	select {
	case e.sem <- struct{}{}:
		return func() { <-e.sem }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("wait for CDP tab slot: %w", ctx.Err())
	}
}

func (e *CDPEngine) openLoadedPage(ctx context.Context, html string, scale float64) (*rod.Page, func(), error) {
	release, err := e.acquireTab(ctx)
	if err != nil {
		return nil, nil, err
	}
	opCtx, cancel := context.WithTimeout(ctx, e.timeout)
	page, err := e.browser.Context(opCtx).Page(proto.TargetCreateTarget{URL: "about:blank"})
	if err != nil {
		cancel()
		release()
		return nil, nil, domain.NewError(domain.ErrKindTransport, "cdp.openLoadedPage", "create page", err)
	}
	cleanup := func() {
		if cErr := page.Close(); cErr != nil {
			_ = cErr
		}
		cancel()
		release()
	}

	if err := page.SetDocumentContent(html); err != nil {
		cleanup()
		return nil, nil, domain.NewError(domain.ErrKindTransport, "cdp.openLoadedPage", "set document content", err)
	}
	if scale > 0 {
		js := fmt.Sprintf(`() => { document.documentElement.style.setProperty('--scale', '%.4f'); }`, scale)
		if _, err := page.Eval(js); err != nil {
			cleanup()
			return nil, nil, domain.NewError(domain.ErrKindTransport, "cdp.openLoadedPage", "set --scale CSS variable", err)
		}
	}
	if err := (proto.EmulationSetEmulatedMedia{Media: "print"}).Call(page); err != nil {
		cleanup()
		return nil, nil, domain.NewError(domain.ErrKindTransport, "cdp.openLoadedPage", "set print emulated media", err)
	}
	return page, cleanup, nil
}

// MeasurePrintHeight measures rendered height under CSS print media against one A4 page.
func (e *CDPEngine) MeasurePrintHeight(ctx context.Context, html string, scale float64) (contentPx, pagePx float64, err error) {
	page, cleanup, err := e.openLoadedPage(ctx, html, scale)
	if err != nil {
		return 0, 0, err
	}
	defer cleanup()

	res, err := page.Eval(`() => {
		const el = document.querySelector('main') || document.body;
		return el.getBoundingClientRect().height || document.documentElement.scrollHeight;
	}`)
	if err != nil {
		return 0, 0, domain.NewError(domain.ErrKindTransport, "cdp.MeasurePrintHeight", "evaluate print height", err)
	}
	return res.Value.Num(), a4HeightInches * cssPxPerInch, nil
}

// RenderPDF prints html to A4 PDF bytes via CDP Page.printToPDF.
func (e *CDPEngine) RenderPDF(ctx context.Context, html string, scale float64) ([]byte, error) {
	page, cleanup, err := e.openLoadedPage(ctx, html, scale)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	w := a4WidthInches
	h := a4HeightInches
	zero := 0.0
	stream, err := page.PDF(&proto.PagePrintToPDF{
		PrintBackground:   true,
		PreferCSSPageSize: true,
		PaperWidth:        &w,
		PaperHeight:       &h,
		MarginTop:         &zero,
		MarginBottom:      &zero,
		MarginLeft:        &zero,
		MarginRight:       &zero,
	})
	if err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "cdp.RenderPDF", "print to PDF", err)
	}
	defer func() {
		if cErr := stream.Close(); cErr != nil {
			_ = cErr
		}
	}()
	data, err := io.ReadAll(stream)
	if err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "cdp.RenderPDF", "read PDF stream", err)
	}
	return data, nil
}

func (e *CDPEngine) Close() error {
	if e == nil {
		return nil
	}
	var closeErr error
	if e.browser != nil {
		closeErr = e.browser.Close()
	}
	if e.launcher != nil {
		e.launcher.Kill()
		e.launcher.Cleanup()
	}
	if closeErr != nil {
		return fmt.Errorf("close browser: %w", closeErr)
	}
	return nil
}

var _ PrintEngine = (*CDPEngine)(nil)
