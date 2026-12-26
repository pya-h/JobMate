package kb

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/pya-h/JobMate/internal/domain"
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
	".csv":  true,
	".json": true,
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
// confinement, allowlist, size cap, and UTF-8 validation.
func StageFile(stagingDir, relName string, r io.Reader, limits UploadLimits) (string, error) {
	if limits.MaxFileBytes <= 0 {
		limits = DefaultUploadLimits()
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
	if !utf8.Valid(data) {
		return "", domain.NewError(domain.ErrKindValidationFailed, "kb.StageFile", "file must be valid UTF-8", domain.ErrValidationFailed)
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
	moved := make([]string, 0, len(files))
	for _, rel := range files {
		if err := ValidateKBRelPath(rel); err != nil {
			return moved, err
		}
		src, err := workspace.Confine(stagingDir, rel)
		if err != nil {
			return moved, fmt.Errorf("confine staged src: %w", err)
		}
		targetRel := rel
		ext := strings.ToLower(filepath.Ext(rel))
		if ext == ".csv" || ext == ".json" {
			targetRel = filepath.Join("imports", filepath.Base(rel))
		}
		dst, err := workspace.Confine(kbDir, targetRel)
		if err != nil {
			return moved, fmt.Errorf("confine kb dst: %w", err)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return moved, fmt.Errorf("mkdir kb dst: %w", err)
		}
		data, err := os.ReadFile(src)
		if err != nil {
			return moved, fmt.Errorf("read staged %s: %w", rel, err)
		}
		if err := os.WriteFile(dst, data, 0o600); err != nil {
			return moved, fmt.Errorf("write kb %s: %w", targetRel, err)
		}
		if err := os.Remove(src); err != nil {
			return moved, fmt.Errorf("remove committed staged %s: %w", rel, err)
		}
		moved = append(moved, filepath.ToSlash(targetRel))
	}
	return moved, nil
}

// ExtractZipUpload safely unpacks a KB archive into kbDir with zip-slip,
// symlink, extension-allowlist, UTF-8, and zip-bomb protections.
func ExtractZipUpload(zipPath, kbDir string, limits UploadLimits) ([]string, error) {
	data, err := os.ReadFile(zipPath)
	if err != nil {
		return nil, fmt.Errorf("read zip archive: %w", err)
	}
	return ExtractZipBytes(data, kbDir, limits)
}

func ExtractZipBytes(data []byte, kbDir string, limits UploadLimits) ([]string, error) {
	if limits.MaxFiles <= 0 || limits.MaxFileBytes <= 0 || limits.MaxTotalBytes <= 0 {
		limits = DefaultUploadLimits()
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, domain.NewError(domain.ErrKindValidationFailed, "kb.ExtractZip", "invalid zip archive", err)
	}

	// Validate the entire archive before writing any file so malicious entries
	// leave kbDir completely untouched.
	type plannedFile struct {
		targetRel string
		content   []byte
	}
	var planned []plannedFile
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
		totalBytes += int64(len(content))
		if totalBytes > limits.MaxTotalBytes {
			return nil, domain.NewError(domain.ErrKindValidationFailed, "kb.ExtractZip", "archive exceeds max total decompressed size", domain.ErrValidationFailed)
		}
		if !utf8.Valid(content) {
			return nil, domain.NewError(domain.ErrKindValidationFailed, "kb.ExtractZip", fmt.Sprintf("entry is not valid UTF-8: %s", f.Name), domain.ErrValidationFailed)
		}

		targetRel := filepath.ToSlash(filepath.Clean(f.Name))
		ext := strings.ToLower(filepath.Ext(targetRel))
		if (ext == ".csv" || ext == ".json") && !strings.HasPrefix(targetRel, "imports/") {
			targetRel = "imports/" + filepath.Base(targetRel)
		}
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
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return written, fmt.Errorf("mkdir zip target: %w", err)
		}
		if err := os.WriteFile(dst, pf.content, 0o600); err != nil {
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
