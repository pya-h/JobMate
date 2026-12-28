// Package pdfextract provides bounded, stateless pure-Go PDF text extraction
// powered by pdfcpu, decoding both literal strings and CIDFont /ToUnicode
// CMap hex glyph streams with zero CGO or external binaries.
package pdfextract

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"
)

const (
	maxPDFStreamDecodeBytes = 8 * 1024 * 1024
	maxExtractPages         = 50
)

var (
	btETBlockRE = regexp.MustCompile(`(?s)BT\b(.*?)ET\b`)
	// Match font changes, literal strings, hex strings, TJ array brackets/kerning numbers, and line-move operators.
	pdfTokenRE          = regexp.MustCompile(`(?s)/([A-Za-z0-9_+-]+)\s+[\d.]+\s+Tf|\(((?:\\.|[^\\()])*)\)|<([0-9A-Fa-f]+)>|(\[|\])|(-?\d+(?:\.\d+)?)|\b(Td|TD|Tm|T\*)\b`)
	codespaceBlockRE    = regexp.MustCompile(`(?s)begincodespacerange\b(.*?)\bendcodespacerange\b`)
	codespacePairRE     = regexp.MustCompile(`<([0-9A-Fa-f]+)>\s*<([0-9A-Fa-f]+)>`)
	bfCharBlockRE       = regexp.MustCompile(`(?s)beginbfchar\b(.*?)\bendbfchar\b`)
	bfCharLineRE        = regexp.MustCompile(`<([0-9A-Fa-f]+)>\s*<([0-9A-Fa-f]+)>`)
	bfRangeBlockRE      = regexp.MustCompile(`(?s)beginbfrange\b(.*?)\bendbfrange\b`)
	bfRangeScalarLineRE = regexp.MustCompile(`<([0-9A-Fa-f]+)>\s*<([0-9A-Fa-f]+)>\s*<([0-9A-Fa-f]+)>`)
	bfRangeArrayLineRE  = regexp.MustCompile(`(?s)<([0-9A-Fa-f]+)>\s*<([0-9A-Fa-f]+)>\s*\[(.*?)\]`)
	hexTokenRE          = regexp.MustCompile(`<([0-9A-Fa-f]+)>`)
)

// Result holds decoded text and structural metadata extracted from a PDF.
type Result struct {
	Valid          bool
	PageCount      int
	Text           string
	HasGarbledText bool
}

// IsPDFHeader reports whether data starts with a PDF magic header after optional ASCII whitespace.
func IsPDFHeader(data []byte) bool {
	trimmed := bytes.TrimLeft(data, " \t\r\n")
	return bytes.HasPrefix(trimmed, []byte("%PDF-"))
}

// Extract parses pdfBytes statelessly and extracts selectable text across up to maxExtractPages pages.
func Extract(ctx context.Context, pdfBytes []byte) (Result, error) {
	if len(pdfBytes) == 0 {
		return Result{}, fmt.Errorf("pdf payload is empty")
	}
	// Stateless configuration avoids touching ~/.config/pdfcpu on read-only hosts and containers.
	conf, err := api.LoadConfiguration(api.ConfigurationOptions{Mode: api.ConfigurationModeStateless})
	if err != nil {
		return Result{}, fmt.Errorf("pdfcpu configuration failed: %w", err)
	}
	conf.ValidationMode = model.ValidationRelaxed
	pctx, err := api.ReadContext(ctx, bytes.NewReader(pdfBytes), conf)
	if err != nil {
		return Result{}, fmt.Errorf("pdfcpu failed to parse PDF: %w", err)
	}
	if err := pctx.EnsurePageCount(); err != nil {
		return Result{}, fmt.Errorf("pdfcpu failed to read page count: %w", err)
	}

	res := Result{
		Valid:     true,
		PageCount: pctx.PageCount,
	}

	limit := pctx.PageCount
	if limit > maxExtractPages {
		limit = maxExtractPages
	}
	var allText strings.Builder
	for pageNr := 1; pageNr <= limit; pageNr++ {
		if err := ctx.Err(); err != nil {
			return res, fmt.Errorf("pdf extract canceled: %w", err)
		}
		pageDict, _, _, pdErr := pctx.PageDict(ctx, pageNr, true)
		if pdErr != nil {
			continue
		}
		cmaps := loadPageToUnicodeCMaps(pctx, pageDict)
		content, pcErr := pctx.PageContent(pageDict, pageNr)
		if pcErr != nil {
			continue
		}
		txt := extractTextFromContentStream(content, cmaps)
		if txt != "" {
			if allText.Len() > 0 {
				allText.WriteByte('\n')
			}
			allText.WriteString(txt)
		}
	}
	res.Text = strings.TrimSpace(allText.String())
	for _, r := range res.Text {
		if r == '\uFFFD' || (r >= 0xE000 && r <= 0xF8FF) {
			res.HasGarbledText = true
			break
		}
	}
	return res, nil
}

type cmapTable struct {
	codeLen int // bytes per code (typically 2 for Identity-H CIDFonts)
	mapping map[uint32]string
}

func loadPageToUnicodeCMaps(pctx *model.Context, pageDict types.Dict) map[string]cmapTable {
	out := make(map[string]cmapTable)
	resObj, ok := pageDict["Resources"]
	if !ok {
		return out
	}
	resDict, err := pctx.DereferenceDict(resObj)
	if err != nil || resDict == nil {
		return out
	}
	fontsObj, ok := resDict["Font"]
	if !ok {
		return out
	}
	fontsDict, err := pctx.DereferenceDict(fontsObj)
	if err != nil || fontsDict == nil {
		return out
	}
	for fontName, fontRef := range fontsDict {
		fd, fErr := pctx.DereferenceDict(fontRef)
		if fErr != nil || fd == nil {
			continue
		}
		tuObj, hasTU := fd["ToUnicode"]
		if !hasTU {
			continue
		}
		sd, _, sErr := pctx.DereferenceStreamDict(tuObj)
		if sErr != nil || sd == nil {
			continue
		}
		if dErr := sd.DecodeWithLimit(maxPDFStreamDecodeBytes); dErr != nil {
			continue
		}
		if tbl, ok := parseToUnicodeCMap(string(sd.Content)); ok {
			out[fontName] = tbl
		}
	}
	return out
}

func parseToUnicodeCMap(src string) (cmapTable, bool) {
	tbl := cmapTable{
		codeLen: 2,
		mapping: make(map[uint32]string),
	}

	if csBlock := codespaceBlockRE.FindStringSubmatch(src); len(csBlock) >= 2 {
		if pair := codespacePairRE.FindStringSubmatch(csBlock[1]); len(pair) >= 2 {
			if n := len(pair[1]) / 2; n == 1 || n == 2 {
				tbl.codeLen = n
			}
		}
	}

	for _, blk := range bfCharBlockRE.FindAllStringSubmatch(src, -1) {
		if len(blk) < 2 {
			continue
		}
		for _, m := range bfCharLineRE.FindAllStringSubmatch(blk[1], -1) {
			code, err := strconv.ParseUint(m[1], 16, 32)
			if err != nil {
				continue
			}
			if decoded, ok := decodeUTF16BEHex(m[2]); ok {
				tbl.mapping[uint32(code)] = decoded
			}
		}
	}

	for _, blk := range bfRangeBlockRE.FindAllStringSubmatch(src, -1) {
		if len(blk) < 2 {
			continue
		}
		body := blk[1]
		for _, m := range bfRangeArrayLineRE.FindAllStringSubmatch(body, -1) {
			startCode, err1 := strconv.ParseUint(m[1], 16, 32)
			endCode, err2 := strconv.ParseUint(m[2], 16, 32)
			if err1 != nil || err2 != nil || endCode < startCode || endCode-startCode > 4096 {
				continue
			}
			vals := hexTokenRE.FindAllStringSubmatch(m[3], -1)
			for i, vm := range vals {
				c := startCode + uint64(i)
				if c > endCode {
					break
				}
				if decoded, ok := decodeUTF16BEHex(vm[1]); ok {
					tbl.mapping[uint32(c)] = decoded
				}
			}
		}
		for _, m := range bfRangeScalarLineRE.FindAllStringSubmatch(body, -1) {
			startCode, err1 := strconv.ParseUint(m[1], 16, 32)
			endCode, err2 := strconv.ParseUint(m[2], 16, 32)
			dstStart, err3 := strconv.ParseUint(m[3], 16, 32)
			if err1 != nil || err2 != nil || err3 != nil || endCode < startCode || endCode-startCode > 4096 {
				continue
			}
			for c := startCode; c <= endCode; c++ {
				target := rune(dstStart + (c - startCode))
				tbl.mapping[uint32(c)] = string(target)
			}
		}
	}
	return tbl, len(tbl.mapping) > 0
}

func decodeUTF16BEHex(h string) (string, bool) {
	if len(h)%2 == 1 {
		h = "0" + h
	}
	b, err := hex.DecodeString(h)
	if err != nil || len(b) == 0 {
		return "", false
	}
	if len(b)%2 == 1 {
		return string(b), true
	}
	units := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		units = append(units, uint16(b[i])<<8|uint16(b[i+1]))
	}
	return string(utf16.Decode(units)), true
}

func extractTextFromContentStream(content []byte, cmaps map[string]cmapTable) string {
	var out strings.Builder
	curFont := ""
	blocks := btETBlockRE.FindAllSubmatch(content, -1)
	if len(blocks) == 0 {
		blocks = [][][]byte{{content, content}}
	}
	for _, blk := range blocks {
		if len(blk) < 2 {
			continue
		}
		tokens := pdfTokenRE.FindAllSubmatch(blk[1], -1)
		var line strings.Builder
		wroteText := false
		inTJArray := false
		for _, tok := range tokens {
			switch {
			case len(tok[1]) > 0:
				curFont = string(tok[1])
			case len(tok[2]) > 0:
				line.WriteString(unescapePDFLiteral(tok[2]))
				wroteText = true
			case len(tok[3]) > 0:
				hexStr := string(tok[3])
				if tbl, ok := cmaps[curFont]; ok {
					line.WriteString(decodeHexWithCMap(hexStr, tbl))
				} else if decoded, ok := decodeUTF16BEHex(hexStr); ok {
					line.WriteString(decoded)
				}
				wroteText = true
			case len(tok[4]) > 0:
				inTJArray = string(tok[4]) == "["
			case len(tok[5]) > 0:
				// Large negative TJ adjustments represent word spaces when no explicit space glyph is emitted.
				if inTJArray && wroteText {
					if adj, err := strconv.ParseFloat(string(tok[5]), 64); err == nil && adj <= -100 {
						appendSpaceIfNeeded(&line)
					}
				}
			case len(tok[6]) > 0:
				if wroteText {
					appendSpaceIfNeeded(&line)
				}
			}
		}
		if s := strings.TrimSpace(line.String()); s != "" {
			if out.Len() > 0 {
				out.WriteByte('\n')
			}
			out.WriteString(s)
		}
	}
	return out.String()
}

func appendSpaceIfNeeded(b *strings.Builder) {
	s := b.String()
	if s == "" {
		return
	}
	last := s[len(s)-1]
	if last != ' ' && last != '\n' && last != '\t' {
		b.WriteByte(' ')
	}
}

func decodeHexWithCMap(hexStr string, tbl cmapTable) string {
	step := tbl.codeLen * 2
	if step <= 0 {
		step = 4
	}
	var b strings.Builder
	for i := 0; i+step <= len(hexStr); i += step {
		code, err := strconv.ParseUint(hexStr[i:i+step], 16, 32)
		if err != nil {
			continue
		}
		if s, ok := tbl.mapping[uint32(code)]; ok {
			b.WriteString(s)
		}
	}
	return b.String()
}

func unescapePDFLiteral(raw []byte) string {
	var b strings.Builder
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' || i+1 >= len(raw) {
			b.WriteByte(raw[i])
			continue
		}
		i++
		switch raw[i] {
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case '(', ')', '\\':
			b.WriteByte(raw[i])
		default:
			b.WriteByte(raw[i])
		}
	}
	return b.String()
}
