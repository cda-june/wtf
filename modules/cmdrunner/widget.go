package cmdrunner

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unicode"

	"github.com/creack/pty"
	"github.com/rivo/tview"
	"github.com/wtfutil/wtf/logger"
	"github.com/wtfutil/wtf/view"
)

// Widget contains the data for this widget
type Widget struct {
	view.TextWidget

	settings *Settings

	m          sync.Mutex
	buffer     *bytes.Buffer
	runChan    chan bool
	redrawChan chan bool
}

// NewWidget creates a new instance of the widget
func NewWidget(tviewApp *tview.Application, redrawChan chan bool, settings *Settings) *Widget {
	widget := Widget{
		TextWidget: view.NewTextWidget(tviewApp, redrawChan, nil, settings.Common),

		settings: settings,
		buffer:   &bytes.Buffer{},
	}

	widget.View.SetWrap(true)
	widget.View.SetScrollable(true)

	widget.runChan = make(chan bool)
	widget.redrawChan = make(chan bool)
	go runCommandLoop(&widget)
	go redrawLoop(&widget)
	widget.runChan <- true

	return &widget
}

// Refresh signals the runCommandLoop to continue, or triggers a re-draw if the
// command is still running.
func (widget *Widget) Refresh() {
	// Try to run the command. If the command is still running, let it keep
	// running and do a refresh instead. Otherwise, the widget will redraw when
	// the command completes.
	select {
	case widget.runChan <- true:
	default:
		widget.redrawChan <- true
	}
}

// String returns the string representation of the widget
func (widget *Widget) String() string {
	args := strings.Join(widget.settings.args, " ")

	if args != "" {
		return fmt.Sprintf("%s %s", widget.settings.cmd, args)
	}

	return widget.settings.cmd
}

func (widget *Widget) Write(p []byte) (n int, err error) {
	widget.m.Lock()
	defer widget.m.Unlock()

	// Write the new data into the buffer
	n, err = widget.buffer.Write(p)

	// Remove lines that exceed maxLines
	lines := widget.countLines()
	if lines > widget.settings.maxLines {
		err = widget.drainLines(lines - widget.settings.maxLines)
	}

	return n, err
}

/* -------------------- Unexported Functions -------------------- */

// countLines counts the lines of data in the buffer
func (widget *Widget) countLines() int {
	return bytes.Count(widget.buffer.Bytes(), []byte{'\n'})
}

// drainLines removed the first n lines from the buffer
func (widget *Widget) drainLines(n int) error {
	for i := 0; i < n; i++ {
		_, err := widget.buffer.ReadBytes('\n')
		if err != nil {
			return err
		}
	}

	return nil
}

func (widget *Widget) environment() []string {
	envs := os.Environ()
	envs = append(
		envs,
		fmt.Sprintf("WTF_WIDGET_WIDTH=%d", widget.settings.width),
		fmt.Sprintf("WTF_WIDGET_HEIGHT=%d", widget.settings.height),
	)
	return envs
}

func runCommandLoop(widget *Widget) {
	// Run the command forever in a loop. Refresh() will put a value into the
	// channel to signal the loop to continue.
	for {
		<-widget.runChan
		widget.resetBuffer()
		cmd := exec.Command(widget.settings.cmd, widget.settings.args...)
		cmd.Env = widget.environment()
		cmd.Dir = widget.settings.workingDir
		var err error
		if widget.settings.pty {
			err = runCommandPty(widget, cmd)
		} else {
			err = runCommand(widget, cmd)
		}
		if err != nil {
			widget.handleError(err)
		}
		widget.redrawChan <- true
	}
}

func runCommand(widget *Widget, cmd *exec.Cmd) error {
	cmd.Stdout = widget
	return cmd.Run()
}

func runCommandPty(widget *Widget, cmd *exec.Cmd) error {
	f, err := pty.Start(cmd)
	// The command has exited, print any error messages
	if err != nil {
		if widget.settings.ptySuppressErrors {
			return cmd.Wait()
		} else {
			return err
		}
	}

	// Make sure to close the pty at the end.
	defer func() { _ = f.Close() }() // Best effort.

	// Handle pty size.
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGWINCH)
	go func() {
		for range ch {
			if err := pty.InheritSize(os.Stdin, f); err != nil {
				logger.Log(fmt.Sprintf("error resizing pty: %s", err))
			}
		}
	}()
	ch <- syscall.SIGWINCH                        // Initial resize.
	defer func() { signal.Stop(ch); close(ch) }() // Cleanup signals when done.

	// Extract output
	_, err = io.Copy(widget.buffer, f)
	if err != nil {
		if widget.settings.ptySuppressErrors && errors.Is(err, syscall.EIO) {
			return cmd.Wait()
		}
		return err
	}
	return cmd.Wait()
}

func (widget *Widget) handleError(err error) {
	widget.m.Lock()
	defer widget.m.Unlock()
	_, writeErr := widget.buffer.WriteString(err.Error())
	if writeErr != nil {
		return
	}
}

func redrawLoop(widget *Widget) {
	for {
		widget.Redraw(widget.content)
		if widget.settings.tail {
			widget.View.ScrollToEnd()
		}
		<-widget.redrawChan
	}
}

func (widget *Widget) content() (string, string, bool) {
	widget.m.Lock()
	result := widget.buffer.String()
	widget.m.Unlock()

	ansiTitle := tview.TranslateANSI(tview.Escape(widget.CommonSettings().Title))
	if ansiTitle == defaultTitle {
		ansiTitle = tview.TranslateANSI(tview.Escape(widget.String()))
	}
	ansiResult := renderOSC8(result)

	return ansiTitle, ansiResult, false
}

// osc8Re matches a standard OSC 8 hyperlink:
//
//	ESC ] 8 ; <params> ; <URI> (BEL | ST) <text> ESC ] 8 ; ; (BEL | ST)
//
// where ST is "ESC \" and BEL is 0x07. Group 1 is the URI, group 2 the
// visible link text.
var osc8Re = regexp.MustCompile(`\x1b\]8;[^;]*;([^\x07\x1b]*)(?:\x07|\x1b\\)([\s\S]*?)\x1b\]8;;(?:\x07|\x1b\\)`)

// renderOSC8 converts inbound OSC 8 hyperlinks in raw command output into
// tview's native [:::url]text[:::-] hyperlink tags, while leaving all other
// content to the existing Escape/TranslateANSI pipeline.
//
// Ordering matters: OSC 8 must be extracted BEFORE TranslateANSI (which
// silently drops it), and the tview tag must be emitted AFTER Escape (which
// would otherwise neutralise the brackets). We bridge the two phases with a
// NUL-delimited placeholder that survives both Escape and TranslateANSI.
func renderOSC8(raw string) string {
	type link struct {
		uri  string
		text string
	}
	var links []link

	stripped := osc8Re.ReplaceAllStringFunc(raw, func(match string) string {
		sub := osc8Re.FindStringSubmatch(match)
		idx := len(links)
		links = append(links, link{uri: sub[1], text: sub[2]})
		return "\x00" + strconv.Itoa(idx) + "\x00"
	})

	out := tview.TranslateANSI(tview.Escape(stripped))

	for i, l := range links {
		placeholder := "\x00" + strconv.Itoa(i) + "\x00"
		var replacement string
		if validHyperlinkURI(l.uri) {
			replacement = "[:::" + l.uri + "]" + tview.TranslateANSI(tview.Escape(l.text)) + "[:::-]"
		} else {
			replacement = tview.TranslateANSI(tview.Escape(l.text))
		}
		out = strings.Replace(out, placeholder, replacement, 1)
	}

	return out
}

// validHyperlinkURI reports whether uri is safe to embed in a tview [:::url]
// tag: non-empty, ASCII-only, and free of '[' or ']' (tview's tag parser
// cannot represent those). Anything else falls back to plain display text.
func validHyperlinkURI(uri string) bool {
	if uri == "" {
		return false
	}
	for _, r := range uri {
		if r < 0x20 || r > unicode.MaxASCII || r == '[' || r == ']' {
			return false
		}
	}
	return true
}

func (widget *Widget) resetBuffer() {
	widget.m.Lock()
	defer widget.m.Unlock()

	widget.buffer.Reset()
}
