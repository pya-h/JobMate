package miner

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/pya-h/JobMate/internal/compute"
	"github.com/pya-h/JobMate/internal/domain"
)

const stateFileName = "miner_state.json"

// State tracks incremental ETag and commit SHA cursors so portfolio mining only
// processes new or modified repositories and commits.
type State struct {
	LinksHash            string                               `json:"links_hash"`
	ProjectsLinksHash    string                               `json:"projects_links_hash,omitempty"`
	ProblemsLinksHash    string                               `json:"problems_links_hash,omitempty"`
	RepoETags            map[string]string                    `json:"repo_etags,omitempty"`
	ReadmeCache          map[string]string                    `json:"readme_cache,omitempty"`
	RepoCache            map[string][]ghRepo                  `json:"repo_cache,omitempty"`
	ProjectAnalysisCache map[string]ProjectAnalysisCacheEntry `json:"project_analysis_cache,omitempty"`
	LastCommitSHA        map[string]string                    `json:"last_commit_sha,omitempty"`
}

func LoadState(stateDir string) (State, error) {
	path := filepath.Join(stateDir, stateFileName)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return State{
				RepoETags:            make(map[string]string),
				ReadmeCache:          make(map[string]string),
				RepoCache:            make(map[string][]ghRepo),
				ProjectAnalysisCache: make(map[string]ProjectAnalysisCacheEntry),
				LastCommitSHA:        make(map[string]string),
			}, nil
		}
		return State{}, fmt.Errorf("read %s: %w", stateFileName, err)
	}
	var st State
	if err := json.Unmarshal(data, &st); err != nil {
		return State{}, fmt.Errorf("decode %s: %w", stateFileName, err)
	}
	if st.RepoETags == nil {
		st.RepoETags = make(map[string]string)
	}
	if st.ReadmeCache == nil {
		st.ReadmeCache = make(map[string]string)
	}
	if st.RepoCache == nil {
		st.RepoCache = make(map[string][]ghRepo)
	}
	if st.ProjectAnalysisCache == nil {
		st.ProjectAnalysisCache = make(map[string]ProjectAnalysisCacheEntry)
	}
	if st.LastCommitSHA == nil {
		st.LastCommitSHA = make(map[string]string)
	}
	return st, nil
}

func SaveState(stateDir string, st State) error {
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return fmt.Errorf("mkdir state dir: %w", err)
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal %s: %w", stateFileName, err)
	}
	dst := filepath.Join(stateDir, stateFileName)
	tmp, err := os.CreateTemp(stateDir, ".miner-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp %s: %w", stateFileName, err)
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			if rmErr := os.Remove(tmpName); rmErr != nil && !os.IsNotExist(rmErr) {
				return
			}
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		if cErr := tmp.Close(); cErr != nil {
			return fmt.Errorf("write %s: %w (close: %w)", stateFileName, err, cErr)
		}
		return fmt.Errorf("write %s: %w", stateFileName, err)
	}
	if err := tmp.Sync(); err != nil {
		if cErr := tmp.Close(); cErr != nil {
			return fmt.Errorf("fsync %s: %w (close: %w)", stateFileName, err, cErr)
		}
		return fmt.Errorf("fsync %s: %w", stateFileName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", stateFileName, err)
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return fmt.Errorf("rename %s: %w", stateFileName, err)
	}
	ok = true
	return nil
}

func LinksHash(links domain.IdentityLinks) string {
	b, err := json.Marshal(links)
	if err != nil {
		return ""
	}
	return compute.HashBLAKE3Hex(b)
}

func HasLinks(links domain.IdentityLinks) bool {
	return links.GitHub != "" || len(links.GitHubs) > 0 || links.Portfolio != "" || links.Website != "" || len(links.Custom) > 0
}
