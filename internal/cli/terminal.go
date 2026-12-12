package cli

import (
	"fmt"
	"io"

	"golang.org/x/term"
)

// terminalDescriptor accepts either side of a terminal, including a
// wrapped input or output stream that exposes its descriptor.
func terminalDescriptor(stream any) (uintptr, bool) {
	file, ok := stream.(interface{ Fd() uintptr })
	if !ok {
		return 0, false
	}
	fd := file.Fd()
	return fd, term.IsTerminal(int(fd))
}

// SIGINT can come from the keyboard or another process. A terminal may
// echo ^C without a newline, so allow a blank line when there was no echo.
// Keep redirected output unchanged.
func finishInterruptLine(stderr io.Writer) {
	if _, ok := terminalDescriptor(stderr); ok {
		fmt.Fprintln(stderr)
	}
}
