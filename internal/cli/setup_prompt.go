package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"golang.org/x/term"
)

type promptPreparation func(io.Reader, io.Writer) error

// prepareSetupPrompt fails closed unless both streams are terminals and
// queued answers can be discarded. Call just before writing the question.
func prepareSetupPrompt(in io.Reader, out io.Writer) error {
	return prepareTerminal(in, out, discardInput)
}

// prepareTerminal checks both streams before discarding any queued input.
func prepareTerminal(in io.Reader, out io.Writer, discard func(uintptr) error) error {
	stdin, inputIsFile := in.(interface{ Fd() uintptr })
	stderr, outputIsFile := out.(interface{ Fd() uintptr })
	if !inputIsFile || !outputIsFile || !term.IsTerminal(int(stdin.Fd())) || !term.IsTerminal(int(stderr.Fd())) {
		// Keep the existing text diagnostic for piped input.
		return confirmationRequired("setup needs terminal confirmation. Use --yes to apply the plan or --dry-run to preview it")
	}
	if discard(stdin.Fd()) != nil {
		return confirmationRequired("setup cannot clear pending terminal input. " + previewBeforeApproval)
	}
	return nil
}

const previewBeforeApproval = "Review the plan with --dry-run, then apply it with --yes"

func confirmationRequired(message string, details ...string) error {
	return withCode(codeConfirmationRequired, &detailedError{summary: message, details: details})
}

func confirmSetup(ctx context.Context, in io.Reader, out io.Writer, preparePrompt promptPreparation) error {
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	if err := preparePrompt(in, out); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(out, "Apply the fixes prompt-jail can make? [y/N]"); err != nil {
		return fmt.Errorf("ask for setup confirmation: %w", err)
	}
	line, err := interruptibleRead(ctx, func() ([]byte, error) { return bufio.NewReader(in).ReadSlice('\n') })
	return confirmationAnswer(line, err)
}

// confirmationAnswer treats a missing or incomplete answer as refusal.
func confirmationAnswer(line []byte, err error) error {
	if errors.Is(err, bufio.ErrBufferFull) {
		return withCode(codeCancelled, errors.New("setup confirmation is too long. No fixes were applied"))
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return withCode(codeCancelled, fmt.Errorf("read setup confirmation: %w", err))
	}
	if err == nil {
		switch strings.ToLower(strings.TrimSpace(string(line))) {
		case "y", "yes":
			return nil
		}
	}
	return withCode(codeCancelled, errors.New("setup cancelled. No fixes were applied"))
}
