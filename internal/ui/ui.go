// Package ui contains terminal output helpers.
package ui

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"text/tabwriter"
)

// Color enables ANSI colours.
var Color = isTTY(os.Stdout) && os.Getenv("NO_COLOR") == ""

// Quiet suppresses informational messages.
var Quiet bool

// Yes answers prompts automatically.
var Yes bool

// Interactive reports whether stdin and stdout are terminals.
func Interactive() bool { return isTTY(os.Stdin) && isTTY(os.Stdout) }

func isTTY(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// SetColor applies the "auto|always|never" setting.
func SetColor(mode string) {
	switch mode {
	case "always":
		Color = true
	case "never":
		Color = false
	case "auto":
		Color = isTTY(os.Stdout)
	}
	if os.Getenv("NO_COLOR") != "" {
		Color = false
	}
}

func wrap(code, s string) string {
	if !Color {
		return s
	}
	return "\033[" + code + "m" + s + "\033[0m"
}

func Bold(s string) string    { return wrap("1", s) }
func Dim(s string) string     { return wrap("2", s) }
func Red(s string) string     { return wrap("31", s) }
func Green(s string) string   { return wrap("32", s) }
func Yellow(s string) string  { return wrap("33", s) }
func Blue(s string) string    { return wrap("34", s) }
func Cyan(s string) string    { return wrap("36", s) }
func Magenta(s string) string { return wrap("35", s) }

// Info prints a status line to stderr.
func Info(format string, a ...any) {
	if !Quiet {
		fmt.Fprintf(os.Stderr, wrap("1;34", "::")+" "+format+"\n", a...)
	}
}

// Warn prints a warning to stderr.
func Warn(format string, a ...any) {
	fmt.Fprintf(os.Stderr, wrap("1;33", "warning:")+" "+format+"\n", a...)
}

// Error prints an error to stderr.
func Error(format string, a ...any) {
	fmt.Fprintf(os.Stderr, wrap("1;31", "error:")+" "+format+"\n", a...)
}

// Confirm asks a yes/no question (default yes).
// stdinReader is shared by every question: a new bufio.Reader per question
// could read ahead and swallow the answers typed for the next ones.
var (
	stdinOnce   sync.Once
	stdinReader *bufio.Reader
)

func stdin() *bufio.Reader {
	stdinOnce.Do(func() { stdinReader = bufio.NewReader(os.Stdin) })
	return stdinReader
}

func Confirm(q string) bool {
	if Yes {
		return true
	}
	if !isTTY(os.Stdin) {
		Warn("not a terminal; pass -y to confirm")
		return false
	}
	fmt.Fprintf(os.Stderr, "%s [Y/n] ", wrap("1", q))
	line, err := stdin().ReadString('\n')
	if err != nil && line == "" {
		return false // end of input: no answer is not a yes
	}
	line = strings.TrimSpace(strings.ToLower(line))
	return line == "" || line == "y" || line == "yes"
}

// ConfirmRisky asks a question whose answer defaults to no: -y does not
// answer it, and without a terminal the answer is no.
func ConfirmRisky(q string) bool {
	if !isTTY(os.Stdin) {
		return false
	}
	fmt.Fprintf(os.Stderr, "%s [y/N] ", wrap("1", q))
	line, _ := stdin().ReadString('\n')
	line = strings.TrimSpace(strings.ToLower(line))
	return line == "y" || line == "yes"
}

// Choose asks the user to pick one option; returns -1 when cancelled.
func Choose(q string, options []string) int {
	if len(options) == 0 {
		return -1
	}
	if Yes || !isTTY(os.Stdin) {
		return 0
	}
	fmt.Fprintln(os.Stderr, wrap("1", q))
	for i, o := range options {
		fmt.Fprintf(os.Stderr, "  %d) %s\n", i+1, o)
	}
	fmt.Fprintf(os.Stderr, "Enter a number [1]: ")
	line, _ := stdin().ReadString('\n')
	line = strings.TrimSpace(line)
	if line == "" {
		return 0
	}
	var n int
	if _, err := fmt.Sscanf(line, "%d", &n); err != nil || n < 1 || n > len(options) {
		return -1
	}
	return n - 1
}

// Table returns a tabwriter for aligned output.
func Table(w io.Writer) *tabwriter.Writer {
	return tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
}

// Truncate shortens s to n runes.
func Truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	if n < 2 {
		return string(r[:n])
	}
	return string(r[:n-1]) + "…"
}

// Width returns the terminal width (COLUMNS or 100).
func Width() int {
	var n int
	if c := os.Getenv("COLUMNS"); c != "" {
		fmt.Sscanf(c, "%d", &n)
	}
	if n <= 0 {
		n = termWidth()
	}
	if n <= 0 {
		n = 100
	}
	return n
}

// Mark is a green ✓ for true and a yellow ! for false (lists of checks).
func Mark(ok bool) string {
	if ok {
		return Green("✓")
	}
	return Yellow("!")
}

// NOf is "1 noun" or "N nouns".
func NOf(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}
