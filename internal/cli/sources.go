package cli

import (
	"context"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/pya-h/JobMate/internal/app"
)

func newSourcesCmd(r *Runner) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "sources",
		Short: "Manage job discovery sources, registry packs, and web refresh",
	}
	cmd.AddCommand(newSourcesListCmd(r))
	cmd.AddCommand(newSourcesAddCmd(r))
	cmd.AddCommand(newSourcesTestCmd(r))
	cmd.AddCommand(newSourcesDiscoverWebCmd(r))
	cmd.AddCommand(newSourcesPullPacksCmd(r))
	return cmd
}

func newSourcesListCmd(r *Runner) *cobra.Command {
	var statusFilter string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List configured and discovered job sources",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()

			sources, err := r.serviceForFlags().ListSources(ctx, r.Flags.UserSlug, statusFilter)
			if err != nil {
				return fmt.Errorf("sources list: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, sources)
			}
			if _, err := fmt.Fprintln(r.Out, styleTitle.Render(fmt.Sprintf("Sources (%d)", len(sources)))); err != nil {
				return fmt.Errorf("write sources header: %w", err)
			}
			for _, s := range sources {
				if _, err := fmt.Fprintf(r.Out, "  %-28s %-14s %-8s health=%.2f fail=%d %s\n",
					s.ID, s.Adapter, s.Status, s.HealthScore, s.FailureCount, s.EndpointURL); err != nil {
					return fmt.Errorf("write source row: %w", err)
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&statusFilter, "status", "", "filter by status (active, paused, pruned)")
	return cmd
}

func newSourcesAddCmd(r *Runner) *cobra.Command {
	var name, adapter string
	cmd := &cobra.Command{
		Use:   "add <url>",
		Short: "Add a custom job board, feed, or ATS URL",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 20*time.Second)
			defer cancel()

			rec, err := r.serviceForFlags().AddSource(ctx, r.Flags.UserSlug, args[0], app.SourceAddOptions{
				Name:    name,
				Adapter: adapter,
			})
			if err != nil {
				return fmt.Errorf("sources add: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, rec)
			}
			if err := renderStatusLine(r.Out, "Added", fmt.Sprintf("%s (%s) -> %s", rec.ID, rec.Adapter, rec.EndpointURL), styleOK); err != nil {
				return err
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "display name for the source")
	cmd.Flags().StringVar(&adapter, "adapter", "", "explicit adapter override (greenhouse, lever, ashby, rss, generic, ...)")
	return cmd
}

func newSourcesTestCmd(r *Runner) *cobra.Command {
	return &cobra.Command{
		Use:   "test <source-id-or-url>",
		Short: "Probe a single source live and inspect extracted jobs",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()

			res, err := r.serviceForFlags().TestSource(ctx, r.Flags.UserSlug, args[0])
			if r.Flags.JSON {
				if encErr := writeJSON(r.Out, res); encErr != nil {
					return encErr
				}
				if err != nil {
					return fmt.Errorf("sources test: %w", err)
				}
				return nil
			}
			if err != nil {
				return fmt.Errorf("sources test: %w", err)
			}
			if err := renderStatusLine(r.Out, "Source", fmt.Sprintf("%s (%s)", res.SourceID, res.Adapter), styleOK); err != nil {
				return err
			}
			if err := renderStatusLine(r.Out, "HTTP", fmt.Sprintf("%d (304=%t, robots=%t)", res.StatusCode, res.NotModified, res.RobotsAllowed), styleDim); err != nil {
				return err
			}
			if err := renderStatusLine(r.Out, "Yield", fmt.Sprintf("%d jobs, %d snowball ATS sources", res.JobsFound, res.SnowballFound), styleOK); err != nil {
				return err
			}
			for _, t := range res.SampleTitles {
				if _, err := fmt.Fprintf(r.Out, "  - %s\n", t); err != nil {
					return fmt.Errorf("write sample title: %w", err)
				}
			}
			return nil
		},
	}
}

func newSourcesDiscoverWebCmd(r *Runner) *cobra.Command {
	var (
		force     bool
		pruneOnly bool
		queries   []string
	)
	cmd := &cobra.Command{
		Use:   "discover-web",
		Short: "Discover and verify new job boards via search router and prune dead sources",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Minute)
			defer cancel()

			rep, err := r.serviceForFlags().DiscoverWebSources(ctx, r.Flags.UserSlug, app.DiscoverWebOptions{
				Force:     force,
				PruneOnly: pruneOnly,
				Queries:   queries,
			})
			if err != nil {
				return fmt.Errorf("sources discover-web: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, rep)
			}
			if err := renderStatusLine(r.Out, "Candidates", fmt.Sprintf("%d found, %d promoted, %d rejected, %d pruned", rep.CandidatesFound, len(rep.Promoted), len(rep.Rejected), len(rep.Pruned)), styleOK); err != nil {
				return err
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "run regardless of refresh interval")
	cmd.Flags().BoolVar(&pruneOnly, "prune-only", false, "only probe and prune dead existing sources")
	cmd.Flags().StringSliceVar(&queries, "query", nil, "custom search query (repeatable)")
	return cmd
}

func newSourcesPullPacksCmd(r *Runner) *cobra.Command {
	var packURL, filePath string
	cmd := &cobra.Command{
		Use:   "pull-packs",
		Short: "Download or load checksum-verified data-only registry packs",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 45*time.Second)
			defer cancel()

			res, err := r.serviceForFlags().PullRegistryPacks(ctx, r.Flags.UserSlug, app.PullPacksOptions{
				URL:      packURL,
				FilePath: filePath,
			})
			if err != nil {
				return fmt.Errorf("sources pull-packs: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, res)
			}
			if err := renderStatusLine(r.Out, "Pack", fmt.Sprintf("%s@%s (%s)", res.PackID, res.Version, res.Checksum), styleOK); err != nil {
				return err
			}
			if err := renderStatusLine(r.Out, "Applied", fmt.Sprintf("%d sources added, %d AI tells loaded", res.SourcesAdded, res.AITellsLoaded), styleDim); err != nil {
				return err
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&packURL, "url", "", "remote pack JSON URL")
	cmd.Flags().StringVar(&filePath, "file", "", "local pack JSON file path")
	return cmd
}

func newDiscoverCmd(r *Runner) *cobra.Command {
	var (
		sourceIDs  []string
		limit      int
		maxSources int
		noSnowball bool
		noRefresh  bool
		force      bool
	)
	cmd := &cobra.Command{
		Use:   "discover",
		Short: "Harvest jobs from due sources with zero LLM tokens and SimHash dedup",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 3*time.Minute)
			defer cancel()

			res, err := r.serviceForFlags().DiscoverJobs(ctx, r.Flags.UserSlug, app.DiscoverOptions{
				SourceIDs:  sourceIDs,
				Limit:      limit,
				MaxSources: maxSources,
				NoSnowball: noSnowball,
				NoRefresh:  noRefresh,
				Force:      force,
			})
			if err != nil {
				return fmt.Errorf("discover: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, res)
			}
			if _, err := fmt.Fprintln(r.Out, styleTitle.Render("JobMate Discovery Complete")); err != nil {
				return fmt.Errorf("write discovery header: %w", err)
			}
			if err := renderStatusLine(r.Out, "Sources", fmt.Sprintf("%d polled, %d skipped, %d not-modified, %d pruned", res.SourcesPolled, res.SourcesSkipped, res.NotModifiedCount, res.SourcesPruned), styleDim); err != nil {
				return err
			}
			if err := renderStatusLine(r.Out, "Jobs", fmt.Sprintf("%d fetched, %d saved, %d duplicates merged", res.RawJobsFetched, res.UniqueJobsSaved, res.DuplicatesMerged), styleOK); err != nil {
				return err
			}
			if err := renderStatusLine(r.Out, "Snowball", fmt.Sprintf("%d new ATS boards discovered", res.SnowballAdded), styleDim); err != nil {
				return err
			}
			if err := renderStatusLine(r.Out, "AI Calls", fmt.Sprintf("%d", res.AICalls), styleOK); err != nil {
				return err
			}
			for _, e := range res.Errors {
				if err := renderStatusLine(r.Out, "Error", e, styleWarn); err != nil {
					return err
				}
			}
			return nil
		},
	}
	cmd.Flags().StringSliceVar(&sourceIDs, "source", nil, "limit discovery to specific source ID(s)")
	cmd.Flags().IntVar(&limit, "limit", 0, "maximum raw jobs to harvest")
	cmd.Flags().IntVar(&maxSources, "max-sources", 0, "maximum sources to poll in this run")
	cmd.Flags().BoolVar(&noSnowball, "no-snowball", false, "disable Type-B ATS slug snowballing")
	cmd.Flags().BoolVar(&noRefresh, "no-refresh", false, "skip periodic web source discovery refresh")
	cmd.Flags().BoolVar(&force, "force", false, "poll active sources regardless of refresh interval")
	return cmd
}
