package one

import (
	"bytes"
	"errors"
	"io"
	"strings"

	"golang.org/x/term"
)

// SSH carries terminal bytes, not physical keys. Translate complete editing
// sequences to x/term's native bindings before its escape parser can consume
// the next keystroke. Never wait for another packet to echo ordinary input.
type managementInput struct {
	io.ReadWriter
	buf    [256]byte
	escape []byte
	ready  bytes.Buffer
	err    error
}

func managementTerminal(ch io.ReadWriter) *term.Terminal {
	return term.NewTerminal(&managementInput{ReadWriter: ch}, "one> ")
}

func (m *managementInput) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for m.ready.Len() == 0 {
		if m.err != nil {
			return 0, m.err
		}
		var n int
		n, m.err = m.ReadWriter.Read(m.buf[:])
		for _, b := range m.buf[:n] {
			if b == '\x1b' {
				m.escape = append(m.escape[:0], b)
				continue
			}
			if len(m.escape) == 0 {
				m.ready.WriteByte(b)
				continue
			}
			// CSI and application cursor keys may be split across SSH reads.
			// Parameter/intermediate bytes precede the final byte (0x40–0x7e).
			m.escape = append(m.escape, b)
			if len(m.escape) > 48 {
				m.ready.Reset()
				m.err = errors.New("terminal key sequence too long")
				return 0, m.err
			}
			if len(m.escape) == 2 && (b == '[' || b == 'O') {
				continue
			}
			if len(m.escape) > 2 && b >= 0x20 && b < 0x40 {
				continue
			}
			m.ready.WriteString(managementKey(string(m.escape)))
			m.escape = m.escape[:0]
		}
	}
	return m.ready.Read(p)
}

func managementKey(seq string) string {
	// Extended keyboard reports may specify press (:1), repeat (:2) or
	// release (:3). Only press and repeat should edit the command.
	if strings.HasSuffix(seq, ":1u") || strings.HasSuffix(seq, ":2u") {
		seq = seq[:len(seq)-3] + "u"
	}
	switch seq {
	case "\x1b[127;9u", "\x1b[127::8;9u", "\x1b[8;9u", "\x1b[27;9;127~", "\x1b[27;9;8~", "\x1b\x15":
		return "\x15" // Cmd-Backspace: erase to the beginning of the line.
	case "\x1b\x7f", "\x1b\b", "\x1b[127;3u", "\x1b[127::8;3u", "\x1b[8;3u", "\x1b[127;5u", "\x1b[27;3;127~":
		return "\x17" // Option-Backspace: erase the previous word.
	case "\x1bb", "\x1b[1;5D", "\x1b[1;3D":
		return "\x1b[1;3D"
	case "\x1bf", "\x1b[1;5C", "\x1b[1;3C":
		return "\x1b[1;3C"
	case "\x1b[1;9D", "\x1bOH", "\x1b[H", "\x1b[1~", "\x1b[7~":
		return "\x01"
	case "\x1b[1;9C", "\x1bOF", "\x1b[F", "\x1b[4~", "\x1b[8~":
		return "\x05"
	case "\x1bOA", "\x1bOB", "\x1bOC", "\x1bOD":
		return "\x1b[" + seq[2:]
	case "\x1b[A", "\x1b[B", "\x1b[C", "\x1b[D", "\x1b[3~", "\x1b[200~", "\x1b[201~":
		return seq
	}
	return ""
}
