package commandline

import (
	"errors"
	"testing"

	"github.com/spf13/pflag"
)

func TestOptionProblemExplainsAnInvalidNumber(t *testing.T) {
	flags := pflag.NewFlagSet("example", pflag.ContinueOnError)
	flags.Uint("count", 0, "Item count")
	err := flags.Parse([]string{"--count", "-1"})

	got, known := OptionProblem(err)
	want := `invalid value "-1" for option --count: use a whole number that is not negative`
	if !known || got != want {
		t.Errorf("OptionProblem = %q, %t, want %q, true", got, known, want)
	}
}

func TestOptionProblemLeavesOtherErrorsToTheCaller(t *testing.T) {
	got, known := OptionProblem(errors.New("could not open a file"))
	if known || got != "" {
		t.Errorf("OptionProblem = %q, %t, want empty text and false", got, known)
	}
}
