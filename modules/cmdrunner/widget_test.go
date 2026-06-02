package cmdrunner

import (
	"strings"
	"testing"
)

func TestRenderOSC8(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "plain text passes through unchanged",
			in:   "just plain text",
			want: "just plain text",
		},
		{
			name: "ST-terminated OSC8 becomes a tview hyperlink tag",
			in:   "\x1b]8;;https://example.com\x1b\\click-me\x1b]8;;\x1b\\",
			want: "[:::https://example.com]click-me[:::-]",
		},
		{
			name: "BEL-terminated OSC8 becomes a tview hyperlink tag",
			in:   "\x1b]8;;https://example.com\aclick-me\x1b]8;;\a",
			want: "[:::https://example.com]click-me[:::-]",
		},
		{
			name: "link embedded in surrounding text",
			in:   "see \x1b]8;;https://x.com\x1b\\here\x1b]8;;\x1b\\ now",
			want: "see [:::https://x.com]here[:::-] now",
		},
		{
			name: "two links on one line",
			in:   "\x1b]8;;https://a.com\x1b\\A\x1b]8;;\x1b\\ and \x1b]8;;https://b.com\x1b\\B\x1b]8;;\x1b\\",
			want: "[:::https://a.com]A[:::-] and [:::https://b.com]B[:::-]",
		},
		{
			name: "non-empty params field is ignored",
			in:   "\x1b]8;id=42;https://x.com\x1b\\label\x1b]8;;\x1b\\",
			want: "[:::https://x.com]label[:::-]",
		},
		{
			name: "ANSI color in display text is translated",
			in:   "\x1b]8;;https://x.com\x1b\\\x1b[32mgreen\x1b[0m\x1b]8;;\x1b\\",
			want: "[:::https://x.com][green:]green[-:-:-][:::-]",
		},
		{
			name: "square bracket in display text is escaped",
			in:   "\x1b]8;;https://x.com\x1b\\[click me]\x1b]8;;\x1b\\",
			want: "[:::https://x.com][click me[][:::-]",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := renderOSC8(tt.in); got != tt.want {
				t.Errorf("renderOSC8(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestRenderOSC8Fallbacks(t *testing.T) {
	t.Run("URI containing a bracket falls back to plain display text", func(t *testing.T) {
		in := "\x1b]8;;https://x.com/[id]\x1b\\name\x1b]8;;\x1b\\"
		got := renderOSC8(in)
		if got != "name" {
			t.Errorf("renderOSC8(%q) = %q, want %q", in, got, "name")
		}
	})
	t.Run("unterminated OSC8 produces no tag and does not panic", func(t *testing.T) {
		in := "\x1b]8;;https://x.com\x1b\\no close here"
		got := renderOSC8(in)
		if strings.Contains(got, "[:::") {
			t.Errorf("expected no hyperlink tag, got %q", got)
		}
	})
}
