package kb

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/pdfextract"
	"github.com/pya-h/JobMate/internal/workspace"
)

type UploadLimits struct {
	MaxFiles      int
	MaxFileBytes  int64
	MaxTotalBytes int64
}

func DefaultUploadLimits() UploadLimits {
	return UploadLimits{
		MaxFiles:      500,
		MaxFileBytes:  5 * 1024 * 1024,
		MaxTotalBytes: 50 * 1024 * 1024,
	}
}

var allowedKBExts = map[string]bool{
	".md":   true,
	".html": true,
	".htm":  true,
	".txt":  true,
	".csv":  true,
	".json": true,
	".pdf":  true,
}

func validateKBContent(ctx context.Context, relName string, data []byte, op string) error {
	if strings.EqualFold(filepath.Ext(relName), ".pdf") {
		if !pdfextract.IsPDFHeader(data) {
			return domain.NewError(domain.ErrKindValidationFailed, op, fmt.Sprintf("invalid PDF header: %s", relName), domain.ErrValidationFailed)
		}
		ext, err := pdfextract.Extract(ctx, data)
		if err != nil {
			return domain.NewError(domain.ErrKindValidationFailed, op, fmt.Sprintf("unreadable PDF %s: %v", relName, err), domain.ErrValidationFailed)
		}
		if strings.TrimSpace(ext.Text) == "" {
			return domain.NewError(domain.ErrKindValidationFailed, op, fmt.Sprintf("PDF contains no selectable text: %s", relName), domain.ErrValidationFailed)
		}
		return nil
	}
	if !utf8.Valid(data) {
		return domain.NewError(domain.ErrKindValidationFailed, op, fmt.Sprintf("file must be valid UTF-8: %s", relName), domain.ErrValidationFailed)
	}
	return nil
}

// KBExtAllowed reports whether relPath carries an extension the KB pipeline can
// process. Callers use it to skip unsupported uploads silently instead of
// failing the whole batch.
func KBExtAllowed(relPath string) bool {
	return allowedKBExts[strings.ToLower(filepath.Ext(relPath))]
}

func ValidateKBRelPath(relPath string) error {
	if strings.ContainsRune(relPath, '\\') || strings.ContainsRune(relPath, 0) {
		return domain.NewError(domain.ErrKindValidationFailed, "kb.upload", "invalid path separator or NUL byte", domain.ErrValidationFailed)
	}
	ext := strings.ToLower(filepath.Ext(relPath))
	if !allowedKBExts[ext] {
		return domain.NewError(domain.ErrKindValidationFailed, "kb.upload", fmt.Sprintf("extension %q not allowed", ext), domain.ErrValidationFailed)
	}
	return nil
}

// StageFile writes a single uploaded document into state/staging/ with strict
// confinement, allowlist, size cap, and UTF-8 validation. Files with unsupported
// extensions are silently skipped (empty rel path, nil error) so one bad upload
// never fails the batch.
func StageFile(stagingDir, relName string, r io.Reader, limits UploadLimits) (string, error) {
	return StageFileContext(context.Background(), stagingDir, relName, r, limits)
}

func StageFileContext(ctx context.Context, stagingDir, relName string, r io.Reader, limits UploadLimits) (string, error) {
	if limits.MaxFileBytes <= 0 {
		limits = DefaultUploadLimits()
	}
	if !KBExtAllowed(relName) {
		return "", nil
	}
	if err := ValidateKBRelPath(relName); err != nil {
		return "", err
	}
	dst, err := workspace.Confine(stagingDir, relName)
	if err != nil {
		return "", fmt.Errorf("confine staged file: %w", err)
	}
	data, err := io.ReadAll(io.LimitReader(r, limits.MaxFileBytes+1))
	if err != nil {
		return "", fmt.Errorf("read staged file: %w", err)
	}
	if int64(len(data)) > limits.MaxFileBytes {
		return "", domain.NewError(domain.ErrKindValidationFailed, "kb.StageFile", "file exceeds max size limit", domain.ErrValidationFailed)
	}
	if err := validateKBContent(ctx, relName, data, "kb.StageFile"); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return "", fmt.Errorf("create staging dir: %w", err)
	}
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		return "", fmt.Errorf("write staged file: %w", err)
	}
	return filepath.ToSlash(filepath.Clean(relName)), nil
}

func ListStaged(stagingDir string) ([]string, error) {
	out := make([]string, 0)
	if _, err := os.Stat(stagingDir); err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, fmt.Errorf("stat staging dir: %w", err)
	}
	err := filepath.WalkDir(stagingDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return walkErr
		}
		rel, err := filepath.Rel(stagingDir, path)
		if err != nil {
			return fmt.Errorf("rel staged path: %w", err)
		}
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list staged files: %w", err)
	}
	sort.Strings(out)
	return out, nil
}

func RemoveStaged(stagingDir, relName string) error {
	dst, err := workspace.Confine(stagingDir, relName)
	if err != nil {
		return fmt.Errorf("confine remove staged: %w", err)
	}
	if err := os.Remove(dst); err != nil {
		if os.IsNotExist(err) {
			return domain.NewError(domain.ErrKindNotFound, "kb.RemoveStaged", relName, domain.ErrNotFound)
		}
		return fmt.Errorf("remove staged file: %w", err)
	}
	return nil
}

// CommitStaged moves all staged uploads into kbDir atomically (routing .csv/.json
// into kb/imports/ so compilation only sees converted .md/.html docs).
func CommitStaged(stagingDir, kbDir string) ([]string, error) {
	files, err := ListStaged(stagingDir)
	if err != nil {
		return nil, err
	}
	type movePlan struct {
		src       string
		dst       string
		targetRel string
		data      []byte
	}
	plans := make([]movePlan, 0, len(files))
	seenDst := make(map[string]bool, len(files))
	for _, rel := range files {
		if !KBExtAllowed(rel) {
			continue // unsupported formats are ignored silently, matching StageFile
		}
		if err := ValidateKBRelPath(rel); err != nil {
			return nil, err
		}
		src, err := workspace.Confine(stagingDir, rel)
		if err != nil {
			return nil, fmt.Errorf("confine staged src: %w", err)
		}
		targetRel := rel
		ext := strings.ToLower(filepath.Ext(rel))
		if ext == ".csv" || ext == ".json" {
			targetRel = filepath.Join("imports", filepath.Base(rel))
		}
		normDst := filepath.ToSlash(filepath.Clean(targetRel))
		if seenDst[strings.ToLower(normDst)] {
			return nil, domain.NewError(domain.ErrKindValidationFailed, "kb.CommitStaged", fmt.Sprintf("conflicting staged destination %q", normDst), domain.ErrValidationFailed)
		}
		seenDst[strings.ToLower(normDst)] = true
		dst, err := workspace.Confine(kbDir, targetRel)
		if err != nil {
			return nil, fmt.Errorf("confine kb dst: %w", err)
		}
		data, err := os.ReadFile(src)
		if err != nil {
			return nil, fmt.Errorf("read staged %s: %w", rel, err)
		}
		plans = append(plans, movePlan{src: src, dst: dst, targetRel: normDst, data: data})
	}
	moved := make([]string, 0, len(plans))
	for _, mp := range plans {
		if err := writeFileAtomic(mp.dst, mp.data); err != nil {
			return moved, fmt.Errorf("write kb %s: %w", mp.targetRel, err)
		}
		if err := os.Remove(mp.src); err != nil {
			return moved, fmt.Errorf("remove committed staged %s: %w", mp.targetRel, err)
		}
		moved = append(moved, mp.targetRel)
	}
	pruneEmptyDirs(stagingDir)
	return moved, nil
}

func pruneEmptyDirs(root string) {
	var dirs []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() && p != root {
			dirs = append(dirs, p)
		}
		return nil
	})
	if err != nil {
		return
	}
	for _, dir := range slices.Backward(dirs) {
		if rmErr := os.Remove(dir); rmErr != nil {
			continue // non-empty directories are expected to remain
		}
	}
}

func writeFileAtomic(dst string, data []byte) (retErr error) {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return fmt.Errorf("mkdir %s: %w", filepath.Dir(dst), err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".kb-upload-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			if rmErr := os.Remove(tmpName); rmErr != nil && !os.IsNotExist(rmErr) && retErr == nil {
				retErr = fmt.Errorf("cleanup temp file: %w", rmErr)
			}
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		if cErr := tmp.Close(); cErr != nil {
			return fmt.Errorf("write temp file: %w", errors.Join(err, fmt.Errorf("close temp: %w", cErr)))
		}
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		if cErr := tmp.Close(); cErr != nil {
			return fmt.Errorf("sync temp file: %w", errors.Join(err, fmt.Errorf("close temp: %w", cErr)))
		}
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return fmt.Errorf("rename temp file: %w", err)
	}
	ok = true
	return nil
}

const maxZipCompressionRatio = 100

// ExtractZipUpload safely unpacks a KB archive into kbDir with zip-slip,
// symlink, extension-allowlist, UTF-8, and zip-bomb protections.
func ExtractZipUpload(zipPath, kbDir string, limits UploadLimits) (paths []string, retErr error) {
	return ExtractZipUploadContext(context.Background(), zipPath, kbDir, limits)
}

func ExtractZipUploadContext(ctx context.Context, zipPath, kbDir string, limits UploadLimits) (paths []string, retErr error) {
	if limits.MaxFiles <= 0 || limits.MaxFileBytes <= 0 || limits.MaxTotalBytes <= 0 {
		limits = DefaultUploadLimits()
	}
	info, err := os.Stat(zipPath)
	if err != nil {
		return nil, fmt.Errorf("stat zip archive: %w", err)
	}
	if info.Size() > limits.MaxTotalBytes {
		return nil, domain.NewError(domain.ErrKindValidationFailed, "kb.ExtractZip", "zip archive exceeds max size limit", domain.ErrValidationFailed)
	}
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, domain.NewError(domain.ErrKindValidationFailed, "kb.ExtractZip", "invalid zip archive", err)
	}
	defer func() {
		if closeErr := zr.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close zip archive: %w", closeErr)
		}
	}()
	return extractZipReader(ctx, &zr.Reader, kbDir, limits)
}

func ExtractZipBytes(data []byte, kbDir string, limits UploadLimits) ([]string, error) {
	if limits.MaxFiles <= 0 || limits.MaxFileBytes <= 0 || limits.MaxTotalBytes <= 0 {
		limits = DefaultUploadLimits()
	}
	if int64(len(data)) > limits.MaxTotalBytes {
		return nil, domain.NewError(domain.ErrKindValidationFailed, "kb.ExtractZip", "zip archive exceeds max size limit", domain.ErrValidationFailed)
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, domain.NewError(domain.ErrKindValidationFailed, "kb.ExtractZip", "invalid zip archive", err)
	}
	return extractZipReader(context.Background(), zr, kbDir, limits)
}

func extractZipReader(ctx context.Context, zr *zip.Reader, kbDir string, limits UploadLimits) ([]string, error) {
	// Validate the entire archive before writing any file so malicious entries
	// leave kbDir completely untouched.
	type plannedFile struct {
		targetRel string
		content   []byte
	}
	var planned []plannedFile
	seenDst := make(map[string]bool)
	var totalBytes int64

	for _, f := range zr.File {
		if f.Mode()&os.ModeSymlink != 0 {
			return nil, domain.NewError(domain.ErrKindValidationFailed, "kb.ExtractZip", fmt.Sprintf("symlink entry rejected: %s", f.Name), domain.ErrValidationFailed)
		}
		if strings.ContainsRune(f.Name, '\\') || strings.ContainsRune(f.Name, 0) {
			return nil, domain.NewError(domain.ErrKindValidationFailed, "kb.ExtractZip", fmt.Sprintf("invalid entry path: %s", f.Name), domain.ErrValidationFailed)
		}
		if strings.HasPrefix(f.Name, "/") || hasParentSegment(f.Name) {
			return nil, domain.NewError(domain.ErrKindValidationFailed, "kb.ExtractZip", fmt.Sprintf("path traversal rejected: %s", f.Name), domain.ErrValidationFailed)
		}
		if f.FileInfo().IsDir() {
			continue
		}
		if !KBExtAllowed(f.Name) {
			continue // unsupported formats are ignored silently instead of failing the archive
		}
		if len(planned) >= limits.MaxFiles {
			return nil, domain.NewError(domain.ErrKindValidationFailed, "kb.ExtractZip", "archive exceeds max file count", domain.ErrValidationFailed)
		}
		if err := ValidateKBRelPath(f.Name); err != nil {
			return nil, err
		}

		// Measure actual decompressed stream rather than trusting ZIP header sizes.
		rc, err := f.Open()
		if err != nil {
			return nil, fmt.Errorf("open zip entry %s: %w", f.Name, err)
		}
		content, readErr := io.ReadAll(io.LimitReader(rc, limits.MaxFileBytes+1))
		closeErr := rc.Close()
		if readErr != nil {
			return nil, fmt.Errorf("read zip entry %s: %w", f.Name, readErr)
		}
		if closeErr != nil {
			return nil, fmt.Errorf("close zip entry %s: %w", f.Name, closeErr)
		}
		if int64(len(content)) > limits.MaxFileBytes {
			return nil, domain.NewError(domain.ErrKindValidationFailed, "kb.ExtractZip", fmt.Sprintf("entry exceeds max size: %s", f.Name), domain.ErrValidationFailed)
		}
		if f.CompressedSize64 > 0 && uint64(len(content)) > 64*1024 && uint64(len(content))/f.CompressedSize64 > maxZipCompressionRatio {
			return nil, domain.NewError(domain.ErrKindValidationFailed, "kb.ExtractZip", fmt.Sprintf("suspicious compression ratio rejected: %s", f.Name), domain.ErrValidationFailed)
		}
		totalBytes += int64(len(content))
		if totalBytes > limits.MaxTotalBytes {
			return nil, domain.NewError(domain.ErrKindValidationFailed, "kb.ExtractZip", "archive exceeds max total decompressed size", domain.ErrValidationFailed)
		}
		if err := validateKBContent(ctx, f.Name, content, "kb.ExtractZip"); err != nil {
			return nil, err
		}

		targetRel := filepath.ToSlash(filepath.Clean(f.Name))
		ext := strings.ToLower(filepath.Ext(targetRel))
		if (ext == ".csv" || ext == ".json") && !strings.HasPrefix(targetRel, "imports/") {
			targetRel = "imports/" + filepath.Base(targetRel)
		}
		if seenDst[strings.ToLower(targetRel)] {
			return nil, domain.NewError(domain.ErrKindValidationFailed, "kb.ExtractZip", fmt.Sprintf("duplicate entry destination: %s", targetRel), domain.ErrValidationFailed)
		}
		seenDst[strings.ToLower(targetRel)] = true
		if _, err := workspace.Confine(kbDir, targetRel); err != nil {
			return nil, fmt.Errorf("confine zip entry %s: %w", f.Name, err)
		}
		planned = append(planned, plannedFile{targetRel: targetRel, content: content})
	}

	written := make([]string, 0, len(planned))
	for _, pf := range planned {
		dst, err := workspace.Confine(kbDir, pf.targetRel)
		if err != nil {
			return written, fmt.Errorf("confine write target: %w", err)
		}
		if err := writeFileAtomic(dst, pf.content); err != nil {
			return written, fmt.Errorf("write zip entry %s: %w", pf.targetRel, err)
		}
		written = append(written, pf.targetRel)
	}
	return written, nil
}

func hasParentSegment(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}
