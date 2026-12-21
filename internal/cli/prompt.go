package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/manifoldco/promptui"
	"github.com/manifoldco/promptui/list"
	"github.com/manifoldco/promptui/screenbuf"
	"golang.org/x/term"
)

const (
	promptNavHint = "(back, quit)"
	selectNavHint = "b back · q quit"
)

// Choice is one closed option shown by a Select prompt.
type Choice struct {
	ID    string
	Label string
}

// Prompter is the interactive terminal UI. Production uses promptui; tests
// script answers from stdin.
type Prompter interface {
	Ask(label, def string, validate func(string) error) (string, error)
	Choose(label string, items []Choice, cursor int) (Choice, error)
	Secret(label string) (string, error)
}

func (e *Env) prompter() Prompter {
	if e.Prompt != nil {
		return e.Prompt
	}
	return &termPrompter{stdin: e.Stdin, stdout: e.Stdout}
}

// termPrompter asks with promptui on a real terminal.
type termPrompter struct {
	stdin  io.Reader
	stdout io.Writer
}

func (p *termPrompter) Ask(label, def string, validate func(string) error) (string, error) {
	prompt := promptui.Prompt{
		Label:     label + " " + promptNavHint,
		Default:   def,
		AllowEdit: false,
		Stdin:     asReadCloser(p.stdin),
		Stdout:    asWriteCloser(p.stdout),
		Validate: func(s string) error {
			s = strings.TrimSpace(s)
			if s == "" || isBack(s) || isQuit(s) {
				return nil
			}
			if validate != nil {
				return validate(s)
			}
			return nil
		},
	}
	ans, err := prompt.Run()
	if err != nil {
		return "", mapPromptErr(err)
	}
	return finishAnswer(ans, def)
}

func (p *termPrompter) Secret(label string) (string, error) {
	prompt := promptui.Prompt{
		Label:       label,
		Mask:        '*',
		HideEntered: true,
		Stdin:       asReadCloser(p.stdin),
		Stdout:      asWriteCloser(p.stdout),
	}
	ans, err := prompt.Run()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(ans), nil
}

func (p *termPrompter) Choose(label string, items []Choice, cursor int) (Choice, error) {
	if len(items) == 0 {
		return Choice{}, errors.New("no choices")
	}
	if cursor < 0 || cursor >= len(items) {
		cursor = 0
	}
	labels := make([]string, len(items))
	for i, item := range items {
		labels[i] = item.Label
	}
	idx, err := runSelect(label, labels, cursor, p.stdin, p.stdout)
	if err != nil {
		return Choice{}, err
	}
	return items[idx], nil
}

func finishAnswer(ans, def string) (string, error) {
	ans = strings.TrimSpace(ans)
	if isQuit(ans) {
		return "", errQuit
	}
	if isBack(ans) {
		return "", errBack
	}
	if ans == "" {
		return def, nil
	}
	return ans, nil
}

func mapPromptErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, promptui.ErrInterrupt), errors.Is(err, promptui.ErrEOF), errors.Is(err, io.EOF):
		return errQuit
	default:
		return err
	}
}

// runSelect draws a promptui list and adds the agreed b/q keys. promptui.Select
// has no hook for extra keys, so this uses the same list, screen buffer and
// icons, plus the b/q hint. Keys are read directly so a back/quit does not
// leave a background stdin reader that would swallow the next prompt.
func runSelect(label string, items []string, cursor int, stdin io.Reader, stdout io.Writer) (int, error) {
	size := len(items)
	if size > 10 {
		size = 10
	}
	l, err := list.New(items, size)
	if err != nil {
		return 0, err
	}
	l.SetCursor(cursor)

	in, ok := stdin.(*os.File)
	if !ok {
		return 0, errors.New("select needs a terminal")
	}
	fd := int(in.Fd())
	if !term.IsTerminal(fd) {
		return 0, errors.New("select needs a terminal")
	}
	old, err := term.MakeRaw(fd)
	if err != nil {
		return 0, err
	}
	defer term.Restore(fd, old)

	fmt.Fprint(stdout, "\033[?25l")
	defer fmt.Fprint(stdout, "\033[?25h")
	sb := screenbuf.New(stdout)
	renderSelect(sb, label, l)

	finish := func(err error) (int, error) {
		sb.Reset()
		sb.WriteString("")
		sb.Flush()
		return 0, err
	}

	for {
		key, err := readSelectKey(in)
		if err != nil {
			return finish(mapPromptErr(err))
		}
		switch key {
		case '\r', '\n':
			idx := l.Index()
			sb.Reset()
			sb.Write([]byte(fmt.Sprintf("%s %s: %s", promptui.IconGood, label, items[idx])))
			sb.Flush()
			fmt.Fprint(stdout, "\r\n")
			return idx, nil
		case 3: // Ctrl-C
			return finish(errQuit)
		case 'b', 'B':
			return finish(errBack)
		case 'q', 'Q':
			return finish(errQuit)
		case promptui.KeyNext, 'j':
			l.Next()
		case promptui.KeyPrev, 'k':
			l.Prev()
		case promptui.KeyBackward, 'h':
			l.PageUp()
		case promptui.KeyForward, 'l':
			l.PageDown()
		}
		renderSelect(sb, label, l)
	}
}

func readSelectKey(in *os.File) (rune, error) {
	var b [8]byte
	n, err := in.Read(b[:1])
	if err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, io.EOF
	}
	if b[0] != 0x1b {
		return rune(b[0]), nil
	}
	if !waitSelectByte(in) {
		return 0x1b, nil
	}
	n, err = in.Read(b[1:2])
	if err != nil || n < 1 {
		return 0x1b, err
	}
	if b[1] != '[' && b[1] != 'O' {
		return 0x1b, nil
	}
	if !waitSelectByte(in) {
		return 0x1b, nil
	}
	n, err = in.Read(b[2:3])
	if err != nil || n < 1 {
		return 0x1b, err
	}
	switch b[2] {
	case 'A':
		return promptui.KeyPrev, nil
	case 'B':
		return promptui.KeyNext, nil
	case 'C':
		return promptui.KeyForward, nil
	case 'D':
		return promptui.KeyBackward, nil
	}
	return 0x1b, nil
}

func renderSelect(sb *screenbuf.ScreenBuf, label string, l *list.List) {
	sb.Reset()
	sb.Write([]byte(fmt.Sprintf("%s %s: %s", promptui.IconInitial, label, selectNavHint)))
	visible, active := l.Items()
	for i, item := range visible {
		page := " "
		if i == 0 && l.CanPageUp() {
			page = "↑"
		}
		if i == len(visible)-1 && l.CanPageDown() {
			page = "↓"
		}
		line := fmt.Sprintf("%s   %v", page, item)
		if i == active {
			line = fmt.Sprintf("%s %s %v", page, promptui.IconSelect, item)
		}
		sb.Write([]byte(line))
	}
	sb.Flush()
}

// scriptPrompter drives the wizard in tests from newline-separated answers.
type scriptPrompter struct {
	e     *Env
	in    *bufio.Reader
	stdin io.Reader
}

func (s *scriptPrompter) reader() *bufio.Reader {
	if s.in == nil || s.stdin != s.e.Stdin {
		s.stdin = s.e.Stdin
		s.in = bufio.NewReader(s.e.Stdin)
	}
	return s.in
}

func (s *scriptPrompter) readLine() (string, error) {
	line, err := s.reader().ReadString('\n')
	if err != nil && line == "" {
		return "", errors.New("no answer (end of input)")
	}
	return strings.TrimSpace(line), nil
}

func (s *scriptPrompter) Ask(label, def string, validate func(string) error) (string, error) {
	for {
		if def != "" {
			fmt.Fprintf(s.e.Stdout, "%s [%s] %s: ", label, def, promptNavHint)
		} else {
			fmt.Fprintf(s.e.Stdout, "%s %s: ", label, promptNavHint)
		}
		ans, err := s.readLine()
		if err != nil {
			return "", err
		}
		got, err := finishAnswer(ans, def)
		if err != nil {
			return "", err
		}
		if validate != nil && got != "" {
			if verr := validate(got); verr != nil {
				fmt.Fprintln(s.e.Stdout, verr.Error())
				continue
			}
		}
		return got, nil
	}
}

func (s *scriptPrompter) Choose(label string, items []Choice, cursor int) (Choice, error) {
	if cursor < 0 || cursor >= len(items) {
		cursor = 0
	}
	for {
		fmt.Fprintf(s.e.Stdout, "%s %s\n", label, selectNavHint)
		for i, item := range items {
			mark := " "
			if i == cursor {
				mark = ">"
			}
			fmt.Fprintf(s.e.Stdout, "  %s %s\n", mark, item.Label)
		}
		ans, err := s.readLine()
		if err != nil {
			return Choice{}, err
		}
		if isQuit(ans) {
			return Choice{}, errQuit
		}
		if isBack(ans) {
			return Choice{}, errBack
		}
		if ans == "" {
			return items[cursor], nil
		}
		if i, ok := matchChoice(items, ans); ok {
			return items[i], nil
		}
		fmt.Fprintln(s.e.Stdout, "Please choose one of the listed answers.")
	}
}

func (s *scriptPrompter) Secret(label string) (string, error) {
	if s.e.ReadPassword == nil {
		return "", errors.New("no password reader")
	}
	prompt := label
	if !strings.Contains(prompt, promptNavHint) {
		prompt += " " + promptNavHint
	}
	raw, err := s.e.ReadPassword(prompt + ": ")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(raw), nil
}

func matchChoice(items []Choice, ans string) (int, bool) {
	want := strings.ToLower(strings.TrimSpace(ans))
	for i, item := range items {
		if strings.ToLower(item.ID) == want || strings.ToLower(item.Label) == want {
			return i, true
		}
	}
	aliases := map[string]string{"y": "yes", "n": "no", "k": "keep", "r": "remove"}
	if id, ok := aliases[want]; ok {
		for i, item := range items {
			if strings.ToLower(item.ID) == id {
				return i, true
			}
		}
	}
	return 0, false
}

func yesNoItems() []Choice {
	return []Choice{{ID: "yes", Label: "Yes"}, {ID: "no", Label: "No"}}
}

func cursorFor(items []Choice, id string) int {
	for i, item := range items {
		if item.ID == id {
			return i
		}
	}
	return 0
}

type nopReadCloser struct{ io.Reader }

func (nopReadCloser) Close() error { return nil }

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

func asReadCloser(r io.Reader) io.ReadCloser {
	if r == nil {
		return nil
	}
	if c, ok := r.(io.ReadCloser); ok {
		return c
	}
	return nopReadCloser{r}
}

func asWriteCloser(w io.Writer) io.WriteCloser {
	if w == nil {
		return nil
	}
	if c, ok := w.(io.WriteCloser); ok {
		return c
	}
	return nopWriteCloser{w}
}
