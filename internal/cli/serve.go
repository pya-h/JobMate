package cli

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/pya-h/JobMate/internal/api"
	"github.com/pya-h/JobMate/ui"
)

func newServeCmd(r *Runner) *cobra.Command {
	var host string
	var port int
	var openBrowser bool
	var allowFullAuto bool

	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Start the single-owner HTTP/SSE server and embedded web UI",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runServe(cmd.Context(), r, host, port, openBrowser, allowFullAuto)
		},
	}
	cmd.Flags().StringVar(&host, "host", api.DefaultHost, "interface to bind (non-loopback requires JOBMATE_SERVER_TOKEN)")
	cmd.Flags().IntVar(&port, "port", api.DefaultPort, "TCP port to listen on")
	cmd.Flags().BoolVar(&openBrowser, "open", false, "open the web UI in the default browser")
	cmd.Flags().BoolVar(&allowFullAuto, "allow-full-auto", false, "permit full_auto apply mode requests via HTTP API")
	return cmd
}

func newUICmd(r *Runner) *cobra.Command {
	var host string
	var port int
	var allowFullAuto bool

	cmd := &cobra.Command{
		Use:   "ui",
		Short: "Start the local server and open the web UI in a browser",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runServe(cmd.Context(), r, host, port, true, allowFullAuto)
		},
	}
	cmd.Flags().StringVar(&host, "host", api.DefaultHost, "interface to bind (non-loopback requires JOBMATE_SERVER_TOKEN)")
	cmd.Flags().IntVar(&port, "port", api.DefaultPort, "TCP port to listen on")
	cmd.Flags().BoolVar(&allowFullAuto, "allow-full-auto", false, "permit full_auto apply mode requests via HTTP API")
	return cmd
}

func runServe(parentCtx context.Context, r *Runner, host string, port int, openBrowser, allowFullAuto bool) error {
	host = strings.TrimSpace(host)
	if host == "" {
		return fmt.Errorf("configure server: host must not be empty (use 127.0.0.1 for loopback or 0.0.0.0 with %s)", api.EnvServerToken)
	}
	token := strings.TrimSpace(os.Getenv(api.EnvServerToken))
	var allowedOrigins []string
	if rawOrigins := strings.TrimSpace(os.Getenv("JOBMATE_ALLOWED_ORIGINS")); rawOrigins != "" {
		for _, o := range strings.Split(rawOrigins, ",") {
			if t := strings.TrimSpace(o); t != "" {
				allowedOrigins = append(allowedOrigins, t)
			}
		}
	}
	if !allowFullAuto {
		switch strings.ToLower(strings.TrimSpace(os.Getenv("JOBMATE_ALLOW_FULL_AUTO"))) {
		case "1", "true", "yes":
			allowFullAuto = true
		}
	}
	srvCfg := api.ServerConfig{
		Host:            host,
		Port:            port,
		AuthToken:       token,
		AllowedOrigins:  allowedOrigins,
		DefaultUserSlug: r.Flags.UserSlug,
		AllowFullAuto:   allowFullAuto,
	}
	srv, err := api.NewServer(r.Service, srvCfg, ui.Assets)
	if err != nil {
		return fmt.Errorf("configure server: %w", err)
	}
	defer srv.Close()

	addr := net.JoinHostPort(host, strconv.Itoa(port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", addr, err)
	}
	defer func() {
		if cErr := ln.Close(); cErr != nil && !errors.Is(cErr, net.ErrClosed) {
			return
		}
	}()

	displayURL := fmt.Sprintf("http://%s", ln.Addr().String())
	if host == "0.0.0.0" || host == "::" {
		if tcpAddr, ok := ln.Addr().(*net.TCPAddr); ok {
			displayURL = fmt.Sprintf("http://127.0.0.1:%d", tcpAddr.Port)
		}
	}

	ctx, stop := signal.NotifyContext(parentCtx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	httpSrv := srv.NewHTTPServer(ln.Addr().String())
	httpSrv.BaseContext = func(net.Listener) context.Context { return ctx }

	if r.Flags.JSON {
		if err := writeJSON(r.Out, map[string]any{
			"url":           displayURL,
			"bind":          ln.Addr().String(),
			"default_user":  r.Flags.UserSlug,
			"auth_required": token != "",
		}); err != nil {
			return err
		}
	} else {
		if _, err := fmt.Fprintln(r.Out, styleTitle.Render("JobMate Server Running")); err != nil {
			return fmt.Errorf("write banner: %w", err)
		}
		if err := renderStatusLine(r.Out, "URL", displayURL, styleOK); err != nil {
			return err
		}
		if err := renderStatusLine(r.Out, "Bind", ln.Addr().String(), styleDim); err != nil {
			return err
		}
		if err := renderStatusLine(r.Out, "Default User", r.Flags.UserSlug, styleDim); err != nil {
			return err
		}
		authLabel := "disabled (loopback only)"
		if token != "" {
			authLabel = "Bearer token enabled"
		}
		if err := renderStatusLine(r.Out, "Auth", authLabel, styleDim); err != nil {
			return err
		}
	}

	if openBrowser {
		tryOpenBrowser(displayURL)
	}

	errCh := make(chan error, 1)
	go func() {
		err := httpSrv.Serve(ln)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case err := <-errCh:
		if err != nil {
			return fmt.Errorf("serve http: %w", err)
		}
		return nil
	case <-ctx.Done():
		// Cancel active background/sync operations and close SSE streams first so
		// HTTP shutdown releases immediately instead of stalling for 5s.
		srv.CancelAll()
		srv.Hub().Close()
		shutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := httpSrv.Shutdown(shutCtx); err != nil {
			return fmt.Errorf("shutdown http server: %w", err)
		}
		return <-errCh
	}
}

func tryOpenBrowser(targetURL string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", targetURL)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", targetURL)
	default:
		cmd = exec.Command("xdg-open", targetURL)
	}
	if err := cmd.Start(); err != nil {
		return
	}
	go func() {
		if err := cmd.Wait(); err != nil {
			return
		}
	}()
}
