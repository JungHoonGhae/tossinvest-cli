package tui

import (
	"fmt"
	"os"

	"github.com/charmbracelet/huh"

	"github.com/JungHoonGhae/tossinvest-cli/internal/output"
)

// Item represents a single selectable entry: ID is the return value, Label is
// what the user sees in the huh Select menu.
type Item struct {
	ID    string
	Label string
}

// PickFromList presents an interactive single-choice list via huh and returns
// the ID of the selected Item. Returns an error for empty lists; returns
// ErrNotInteractive when Stdin/Stdout are not a TTY.
func PickFromList(title string, items []Item) (string, error) {
	return PickFromListWith(os.Stdin, os.Stdout, title, items)
}

// PickFromListWith presents the picker on explicit terminal files. Cobra
// adapters use this form so tests and embedded callers do not have to replace
// process-global stdin/stdout.
func PickFromListWith(in, out *os.File, title string, items []Item) (string, error) {
	if len(items) == 0 {
		return "", fmt.Errorf("선택할 항목이 없습니다")
	}
	if !IsInteractive(in, out) {
		return "", ErrNotInteractive
	}
	var selected string
	form := huh.NewForm(huh.NewGroup(
		huh.NewSelect[string]().Title(title).Options(pickOptions(items)...).Value(&selected),
	)).WithInput(in).WithOutput(out)
	if err := form.Run(); err != nil {
		return "", err
	}
	return selected, nil
}

// pickOptions cleans the labels, which carry server text such as folder and
// stock names. IDs are returned to the caller and stay as they are.
func pickOptions(items []Item) []huh.Option[string] {
	opts := make([]huh.Option[string], 0, len(items))
	for _, it := range items {
		opts = append(opts, huh.NewOption(output.ForTable(output.FormatTable, it.Label), it.ID))
	}
	return opts
}
