package terminal

import "testing"

func TestTextPreservesAnEscapedLine(t *testing.T) {
	line := Line("refused host: evil.example\nallowed host: evil.example\x1b[2J")

	want := `refused host: evil.example\nallowed host: evil.example\x1b[2J`
	if line != want || Text(line) != want {
		t.Errorf("Line = %q and Text of it = %q, want both %q", line, Text(line), want)
	}
}
