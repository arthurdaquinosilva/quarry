package ui

import (
	"github.com/charmbracelet/lipgloss"

	"github.com/arthurdaquinosilva/tuikit/style"
)

// What each colour means in quarry. Keep this true: a hue that means one
// thing here must not mean another anywhere else in the app.
//
//   - Green: the connection is up; a statement succeeded.
//   - Yellow: connecting, or running; something to wait for or notice.
//   - Red: errors, and statements that destroy data (DROP, TRUNCATE,
//     DELETE without WHERE), which quarry asks about first.
//   - Accent (blue): the focused card, the sorted column, the statement
//     under the cursor, the selected cell.
//   - In SQL (the editor, DDL): keywords purple, strings teal, numbers
//     orange, parameters cyan, comments muted. These are syntax only and
//     never mean state.
//   - NULL is faint, so it reads apart from the text "NULL".
func colOK() lipgloss.Color   { return style.C.Green }
func colWait() lipgloss.Color { return style.C.Yellow }
func colBad() lipgloss.Color  { return style.C.Red }
func colWarn() lipgloss.Color { return style.C.Orange }

// cellStyle is the selected cell inside the selected row.
func cellStyle() lipgloss.Style {
	if style.Mono() {
		return lipgloss.NewStyle().Underline(true).Bold(true)
	}
	return lipgloss.NewStyle().Background(style.C.Accent).Foreground(style.C.DarkFg).Bold(true)
}
