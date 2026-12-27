package workspace

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/pya-h/JobMate/internal/domain"
)

const (
	DefaultUserSlug = "default"
	maxSlugLen      = 64
)

var validSlugRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// Paths holds the confined filesystem layout for a single user workspace.
type Paths struct {
	Root         string
	UserSlug     string
	UserDir      string
	KBDir        string
	KBImportsDir string
	KBTplDir     string
	ConfigDir    string
	ConfigFile   string
	StateDir     string
	StagingDir   string
	LogsDir      string
	OutputDir    string
	PendingDir   string
	AppliedDir   string
	ArchiveDir   string
	ReportsDir   string
}

func ValidateUserSlug(slug string) (string, error) {
	s := strings.TrimSpace(strings.ToLower(slug))
	if s == "" {
		s = DefaultUserSlug
	}
	if len(s) > maxSlugLen || !validSlugRE.MatchString(s) {
		return "", domain.NewError(
			domain.ErrKindValidationFailed,
			"workspace.ValidateUserSlug",
			fmt.Sprintf("invalid user slug %q (allowed: lowercase a-z, 0-9, _, -, max %d chars)", slug, maxSlugLen),
			domain.ErrValidationFailed,
		)
	}
	return s, nil
}

func Resolve(workspacesRoot, userSlug string) (Paths, error) {
	slug, err := ValidateUserSlug(userSlug)
	if err != nil {
		return Paths{}, err
	}
	if strings.TrimSpace(workspacesRoot) == "" {
		workspacesRoot = "./workspaces"
	}
	absRoot, err := filepath.Abs(workspacesRoot)
	if err != nil {
		return Paths{}, fmt.Errorf("resolve workspaces root: %w", err)
	}
	userDir := filepath.Join(absRoot, slug)
	if err := ensureContained(absRoot, userDir); err != nil {
		return Paths{}, err
	}

	p := Paths{
		Root:         absRoot,
		UserSlug:     slug,
		UserDir:      userDir,
		KBDir:        filepath.Join(userDir, "kb"),
		KBImportsDir: filepath.Join(userDir, "kb", "imports"),
		KBTplDir:     filepath.Join(userDir, "kb", "templates"),
		ConfigDir:    filepath.Join(userDir, "config"),
		ConfigFile:   filepath.Join(userDir, "config", "config.toml"),
		StateDir:     filepath.Join(userDir, "state"),
		StagingDir:   filepath.Join(userDir, "state", "staging"),
		LogsDir:      filepath.Join(userDir, "state", "logs"),
		OutputDir:    filepath.Join(userDir, "output"),
		PendingDir:   filepath.Join(userDir, "output", "pending"),
		AppliedDir:   filepath.Join(userDir, "output", "applied"),
		ArchiveDir:   filepath.Join(userDir, "output", "archive"),
		ReportsDir:   filepath.Join(userDir, "output", "reports"),
	}
	if err := ensureRealContainedIfExists(absRoot, p.UserDir); err != nil {
		return Paths{}, err
	}
	return p, nil
}

// EnsureDirs creates the workspace directory tree with private owner permissions.
func (p Paths) EnsureDirs() error {
	dirs := []string{
		p.UserDir,
		p.KBDir,
		p.KBImportsDir,
		p.KBTplDir,
		p.ConfigDir,
		p.StateDir,
		p.StagingDir,
		p.LogsDir,
		p.OutputDir,
		p.PendingDir,
		p.AppliedDir,
		p.ArchiveDir,
		p.ReportsDir,
	}
	for _, dir := range dirs {
		if err := ensureRealContainedIfExists(p.Root, dir); err != nil {
			return err
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("create workspace dir %s: %w", dir, err)
		}
		if err := ensureRealContainedIfExists(p.Root, dir); err != nil {
			return err
		}
	}
	return nil
}

// Confine resolves relPath inside baseDir and rejects traversal or symlink escapes.
func Confine(baseDir, relPath string) (string, error) {
	if strings.TrimSpace(relPath) == "" {
		return "", domain.NewError(domain.ErrKindValidationFailed, "workspace.Confine", "empty relative path", domain.ErrValidationFailed)
	}
	if filepath.IsAbs(relPath) {
		return "", domain.NewError(domain.ErrKindValidationFailed, "workspace.Confine", "absolute path is not allowed", domain.ErrValidationFailed)
	}
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return "", fmt.Errorf("resolve base dir: %w", err)
	}
	target := filepath.Join(absBase, filepath.Clean(relPath))
	if err := ensureContained(absBase, target); err != nil {
		return "", err
	}

	// Resolve symlinks on existing ancestors so a symlink inside kb/ cannot escape.
	realBase, baseErr := filepath.EvalSymlinks(absBase)
	if baseErr != nil {
		if os.IsNotExist(baseErr) {
			return target, nil
		}
		return "", domain.NewError(domain.ErrKindValidationFailed, "workspace.Confine", "resolve workspace base symlinks", baseErr)
	}
	realTarget, targetErr := evalExistingPrefix(target)
	if targetErr != nil {
		return "", domain.NewError(domain.ErrKindValidationFailed, "workspace.Confine", "resolve target symlinks", targetErr)
	}
	if err := ensureContained(realBase, realTarget); err != nil {
		return "", err
	}
	return target, nil
}

func ensureRealContainedIfExists(baseDir, target string) error {
	realBase, err := filepath.EvalSymlinks(baseDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return domain.NewError(domain.ErrKindValidationFailed, "workspace.Confine", "resolve workspace root symlinks", err)
	}
	realTarget, err := evalExistingPrefix(target)
	if err != nil {
		return domain.NewError(domain.ErrKindValidationFailed, "workspace.Confine", "resolve workspace path symlinks", err)
	}
	return ensureContained(realBase, realTarget)
}

func evalExistingPrefix(path string) (string, error) {
	curr := path
	suffix := make([]string, 0)
	for {
		resolved, err := filepath.EvalSymlinks(curr)
		if err == nil {
			for i := len(suffix) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, suffix[i])
			}
			return resolved, nil
		}
		if !os.IsNotExist(err) {
			return "", fmt.Errorf("eval symlinks for %s: %w", path, err)
		}
		parent := filepath.Dir(curr)
		if parent == curr {
			return "", fmt.Errorf("eval symlinks for %s: %w", path, err)
		}
		suffix = append(suffix, filepath.Base(curr))
		curr = parent
	}
}

func ensureContained(base, target string) error {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return fmt.Errorf("compute relative path: %w", err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return domain.NewError(
			domain.ErrKindValidationFailed,
			"workspace.Confine",
			"path escapes workspace boundary",
			domain.ErrValidationFailed,
		)
	}
	return nil
}

func (p Paths) Exists() (bool, error) {
	info, err := os.Stat(p.UserDir)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("stat workspace dir: %w", err)
	}
	return info.IsDir(), nil
}
