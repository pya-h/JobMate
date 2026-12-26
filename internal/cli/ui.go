package cli

import (
	"fmt"
	"io"

	"github.com/charmbracelet/huh"
	"github.com/charmbracelet/lipgloss"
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
