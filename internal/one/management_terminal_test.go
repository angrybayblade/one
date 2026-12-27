package one

import (
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

type promptStream struct {
	io.Reader
	io.Writer
}

func TestManagementEditing(t *testing.T) {
	for _, tc := range []struct{ name, input, want string }{
		{"Cmd Backspace", "up old\x1b[127;9uls", "ls"},
		{"Cmd Backspace physical key", "up old\x1b[127::8;9uls", "ls"},
		{"Cmd Backspace press and release", "up old\x1b[127;9:1ul\x1b[127;9:3us", "ls"},
		{"Cmd Backspace legacy", "up old\x15ls", "ls"},
		{"Cmd Backspace before suffix", "up oldls\x02\x02\x1b[8;9u", "ls"},
		{"Option Backspace", "up wrong\x1b\x7fright", "up right"},
		{"Option Ctrl H", "up wrong\x1b\bright", "up right"},
		{"Option Backspace extended", "up wrong\x1b[127;3uright", "up right"},
		{"Option left", "up vm\x1bbnew-", "up new-vm"},
		{"Option right", "up vm\x01\x1bfnew-", "up new-vm"},
		{"Command arrows", "v\x1b[1;9Dup \x1b[1;9Cm", "up vm"},
		{"ordinary arrows", "us\x1b[D\x7fl\x1b[C", "ls"},
		{"delete", "lxs\x1b[D\x1b[D\x1b[3~", "ls"},
		{"ordinary backspace", "lx\x7fs", "ls"},
		{"application arrows", "s\x1bODl", "ls"},
		{"unrecognized", "l\x1b[99;77~s", "ls"},
		{"control punctuation", "l\x1b_s", "ls"},
		{"UTF8", "up é\x1b\x7fvm", "up vm"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, split := range []bool{false, true} {
				var input io.Reader = strings.NewReader(tc.input + "\r")
				if split {
					input = iotest.OneByteReader(input)
				}
				terminal := managementTerminal(promptStream{input, io.Discard})
				got, err := terminal.ReadLine()
				if err != nil || got != tc.want {
					t.Errorf("split=%t: got %q, %v, want %q", split, got, err, tc.want)
				}
			}
		})
	}
}

// The client sends no Enter or subsequent key. Check the erase was echoed
// while the terminal was still waiting for the rest of the command.
func TestManagementBackspaceImmediate(t *testing.T) {
	for _, tc := range []struct {
		key    string
		erased int
	}{
		{"\x1b\x7f", 3},
		{"\x1b[127;9u", 6},
	} {
		var out strings.Builder
		input := io.MultiReader(strings.NewReader("up old"), iotest.OneByteReader(strings.NewReader(tc.key)))
		terminal := managementTerminal(promptStream{input, &out})
		if _, err := terminal.ReadLine(); err != io.EOF {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), strings.Repeat(" ", tc.erased)) {
			t.Errorf("missing erase before next key for %q: %q", tc.key, out.String())
		}
	}
}

func TestManagementEditingBounds(t *testing.T) {
	stream := promptStream{strings.NewReader("\x1b[" + strings.Repeat("1", 10000) + "ls\r"), io.Discard}
	if line, err := managementTerminal(stream).ReadLine(); err == nil || line != "" {
		t.Fatalf("oversized escape: %q %v", line, err)
	}
}

func TestManagementEditingHistory(t *testing.T) {
	stream := promptStream{strings.NewReader("ls\r\x1b[A\r\x1bOA\x15help\r"), io.Discard}
	term := managementTerminal(stream)
	for _, want := range []string{"ls", "ls", "help"} {
		if got, err := term.ReadLine(); err != nil || got != want {
			t.Fatalf("history: %q, %v, want %q", got, err, want)
		}
	}
}
