package cli

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/charmbracelet/huh"
	"github.com/charmbracelet/lipgloss"

	"github.com/pya-h/JobMate/internal/app"
)

var (
	styleTitle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("12"))
	styleOK    = lipgloss.NewStyle().Foreground(lipgloss.Color("10"))
	styleWarn  = lipgloss.NewStyle().Foreground(lipgloss.Color("11"))
	styleErr   = lipgloss.NewStyle().Foreground(lipgloss.Color("9"))
	styleDim   = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
)

func renderStatusLine(w io.Writer, label, value string, badge lipgloss.Style) error {
	if _, err := fmt.Fprintf(w, "  %-18s %s\n", label+":", badge.Render(value)); err != nil {
		return fmt.Errorf("write status line: %w", err)
	}
	return nil
}

// ConfirmInline runs a lightweight single-question confirmation without a full-screen TUI.
func ConfirmInline(title, description string) (bool, error) {
	var accepted bool
	form := huh.NewForm(
		huh.NewGroup(
			huh.NewConfirm().
				Title(title).
				Description(description).
				Value(&accepted),
		),
	)
	if err := form.Run(); err != nil {
		return false, fmt.Errorf("prompt confirmation: %w", err)
	}
	return accepted, nil
}

// CLIInteractor prompts synchronously on interactive TTYs and falls back to
// non-blocking queueing when stdin is piped or --json output is requested.
type CLIInteractor struct {
	JSON bool
}

func isInteractiveTTY() bool {
	fi, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}

func (c CLIInteractor) AskQuestion(_ context.Context, prompt app.QuestionPrompt) (string, bool, error) {
	if c.JSON || !isInteractiveTTY() {
		return "", false, nil
	}
	var answer string
	form := huh.NewForm(
		huh.NewGroup(
			huh.NewInput().
				Title(prompt.Question).
				Description(prompt.Context).
				Value(&answer),
		),
	)
	if err := form.Run(); err != nil {
		return "", false, fmt.Errorf("prompt question: %w", err)
	}
	if answer == "" {
		return "", false, nil
	}
	return answer, true, nil
}

func (c CLIInteractor) RequestApproval(_ context.Context, req app.ApprovalRequest) (bool, bool, error) {
	if c.JSON || !isInteractiveTTY() {
		return false, false, nil
	}
	title := fmt.Sprintf("Submit application for %s @ %s?", req.Role, req.Company)
	accepted, err := ConfirmInline(title, req.Summary)
	if err != nil {
		return false, false, err
	}
	return accepted, true, nil
}

var _ app.Interactor = CLIInteractor{}
