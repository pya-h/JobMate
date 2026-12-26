package compute

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"strings"

	"golang.org/x/net/html"
	"lukechampine.com/blake3"

	"github.com/pya-h/JobMate/internal/ports"
)

// PureKBChunkParser splits Markdown/HTML KB files into heading-bounded chunks
// hashed with BLAKE3 so incremental sync re-parses only modified headings.
type PureKBChunkParser struct{}

func NewKBChunkParser() PureKBChunkParser {
	return PureKBChunkParser{}
}

func (PureKBChunkParser) ParseKBFiles(ctx context.Context, files []ports.RawKBFile) ([]ports.KBChunk, error) {
	chunks := make([]ports.KBChunk, 0, len(files)*4)
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("parse kb files: %w", err)
		}
		lower := strings.ToLower(f.RelPath)
		text := f.Content
		if strings.HasSuffix(lower, ".html") || strings.HasSuffix(lower, ".htm") {
			extracted, err := extractHTMLTextWithHeadings(f.Content)
			if err != nil {
				return nil, fmt.Errorf("extract html %s: %w", f.RelPath, err)
			}
			text = extracted
		}
		chunks = append(chunks, splitMarkdownChunks(f.RelPath, text)...)
	}
	return chunks, nil
}

func HashBLAKE3Hex(data []byte) string {
	sum := blake3.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func splitMarkdownChunks(relPath string, content []byte) []ports.KBChunk {
	lines := strings.Split(strings.ReplaceAll(string(content), "\r\n", "\n"), "\n")
	var out []ports.KBChunk

	heading := ""
	startLine := 1
	var buf []string
	seq := 0

	flush := func(endLine int) {
		body := strings.TrimSpace(strings.Join(buf, "\n"))
		if heading == "" && body == "" {
			return
		}
		seq++
		raw := heading + "\n" + body
		chunkID := fmt.Sprintf("%s#%03d:%s", relPath, seq, slugHeading(heading))
		out = append(out, ports.KBChunk{
			ChunkID:   chunkID,
			RelPath:   relPath,
			Heading:   heading,
			HashHex:   HashBLAKE3Hex([]byte(raw)),
			LineStart: startLine,
			LineEnd:   endLine,
			Body:      []byte(body),
		})
	}

	inFence := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
		}
		if !inFence && (strings.HasPrefix(trimmed, "## ") || strings.HasPrefix(trimmed, "# ")) {
			if i > 0 {
				flush(i)
			}
			heading = strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
			startLine = i + 1
			buf = buf[:0]
			continue
		}
		buf = append(buf, line)
	}
	flush(len(lines))
	return out
}

func extractHTMLTextWithHeadings(data []byte) ([]byte, error) {
	doc, err := html.Parse(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("parse html: %w", err)
	}
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && (n.Data == "script" || n.Data == "style") {
			return
		}
		if n.Type == html.ElementNode {
			switch n.Data {
			case "h1":
				b.WriteString("\n# ")
			case "h2":
				b.WriteString("\n## ")
			case "h3":
				b.WriteString("\n### ")
			case "li":
				b.WriteString("\n- ")
			case "p", "div", "section", "tr", "br":
				b.WriteByte('\n')
			}
		}
		if n.Type == html.TextNode {
			text := strings.TrimSpace(n.Data)
			if text != "" {
				b.WriteString(text)
				b.WriteByte(' ')
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
		if n.Type == html.ElementNode {
			switch n.Data {
			case "h1", "h2", "h3", "p", "li", "tr":
				b.WriteByte('\n')
			}
		}
	}
	walk(doc)
	return []byte(b.String()), nil
}

func slugHeading(h string) string {
	s := strings.ToLower(strings.TrimSpace(h))
	var b strings.Builder
	lastDash := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
		if b.Len() >= 40 {
			break
		}
	}
	res := strings.Trim(b.String(), "-")
	if res == "" {
		return "root"
	}
	return res
}

var _ ports.KBChunkParser = PureKBChunkParser{}
