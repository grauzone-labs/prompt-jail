package cli

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// Leave a yes waiting on the terminal, then answer no when setup asks.
type promptTerminal struct {
	bytes.Buffer
	master   *os.File
	terminal *os.File
}

func (p *promptTerminal) Fd() uintptr { return p.terminal.Fd() }
func (p *promptTerminal) Write(b []byte) (int, error) {
	if bytes.Contains(b, []byte("[y/N]")) {
		if _, err := p.master.WriteString("n\n"); err != nil {
			return 0, err
		}
	}
	return p.Buffer.Write(b)
}

func TestSetupDiscardsInputBeforeAsking(t *testing.T) {
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		// Hosted Linux runners provide a PTY. Fail if that coverage disappears.
		ci, _ := strconv.ParseBool(os.Getenv("CI"))
		if ci || os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatal(err)
		}
		t.Skip(err)
	}
	defer master.Close()
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	terminal, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer terminal.Close()
	if _, err := master.WriteString("y\n"); err != nil {
		t.Fatal(err)
	}
	// Wait for the line discipline to echo the complete queued answer.
	if _, err := io.ReadFull(master, make([]byte, 3)); err != nil {
		t.Fatal(err)
	}
	stderr := &promptTerminal{master: master, terminal: terminal}
	checks := prerequisiteChecks{"podman": {filePrerequisite("Install", t.TempDir()+"/missing", func() error { t.Fatal("queued yes approved the repair"); return nil })}}
	discarded := false
	refused := newRootCommandWithChecks(checks, func(in io.Reader, out io.Writer) error {
		return prepareTerminal(in, out, func(uintptr) error { discarded = true; return io.ErrClosedPipe })
	})
	refused.SetIn(terminal)
	if code := run(refused, []string{"setup", "--backend", "podman"}, io.Discard, stderr); code != 1 || !discarded || !strings.Contains(stderr.String(), "clear pending terminal input") || strings.Contains(stderr.String(), "[y/N]") || !strings.Contains(stderr.String(), "--yes") || !strings.Contains(stderr.String(), "--dry-run") {
		t.Fatalf("discard failure: exit %d: %s", code, stderr)
	}
	stderr.Reset()
	root := newRootCommandWithChecks(checks, prepareSetupPrompt)
	root.SetIn(terminal)
	if code := run(root, []string{"setup", "--backend", "podman"}, io.Discard, stderr); code != 1 || !strings.Contains(stderr.String(), "setup cancelled") {
		t.Fatalf("exit %d: %s", code, stderr)
	}
}
