package app

import (
	"context"
	"fmt"
	"os"

	"github.com/pya-h/JobMate/internal/applog"
	"github.com/pya-h/JobMate/internal/domain"
)

// LogLevel returns the active JOBMATE_LOG_LEVEL used for new process runs.
func (s *Service) LogLevel() string {
	return applog.LevelFromEnv(s.getenv).String()
}

func (s *Service) startProcessLog(ctx context.Context, userSlug, category, title string) (context.Context, *applog.Run) {
	ws, _, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return ctx, applog.FromContext(ctx)
	}
	if err := ws.EnsureDirs(); err != nil {
		return ctx, applog.FromContext(ctx)
	}
	lvl := applog.LevelFromEnv(s.getenv)
	run, err := applog.StartRun(ws.LogsDir, ws.UserSlug, category, title, lvl)
	if err != nil {
		return ctx, applog.FromContext(ctx)
	}
	return applog.WithRun(ctx, run), run
}

// ListLogCategories summarizes recorded process logs per operation category.
func (s *Service) ListLogCategories(userSlug string) ([]applog.CategorySummary, error) {
	ws, _, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return nil, err
	}
	cats, err := applog.ListCategories(ws.LogsDir)
	if err != nil {
		return nil, fmt.Errorf("list log categories: %w", err)
	}
	return cats, nil
}

// ListLogRuns returns recorded operation runs newest-first.
func (s *Service) ListLogRuns(userSlug, category, status string, limit int) ([]applog.RunMeta, error) {
	ws, _, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return nil, err
	}
	runs, err := applog.ListRuns(ws.LogsDir, category, status, limit)
	if err != nil {
		return nil, fmt.Errorf("list log runs: %w", err)
	}
	return runs, nil
}

// GetLogRun reads step-by-step entries for a single recorded run.
func (s *Service) GetLogRun(userSlug, runID, minLevel, stage, query string, limit int) (applog.RunDetail, error) {
	ws, _, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return applog.RunDetail{}, err
	}
	detail, err := applog.ReadRun(ws.LogsDir, runID, minLevel, stage, query, limit)
	if err != nil {
		if os.IsNotExist(err) {
			return applog.RunDetail{}, domain.NewError(domain.ErrKindNotFound, "app.GetLogRun", "log run not found: "+runID, err)
		}
		return applog.RunDetail{}, domain.NewError(domain.ErrKindValidationFailed, "app.GetLogRun", err.Error(), err)
	}
	return detail, nil
}
