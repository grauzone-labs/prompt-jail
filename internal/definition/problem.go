package definition

import (
	"fmt"
	"strconv"
	"strings"
)

// Problem is one thing that is wrong with a definition.
type Problem struct {
	// Line is the reported file line, counted from 1, or 0 when no
	// line can be identified.
	Line int
	// Message says what is wrong and, where there is one way to put it
	// right, how. Text taken from the file stands in it the way quoted
	// returns it.
	Message string
}

// longestValueShown is how many characters of a value from the file a
// message shows.
const longestValueShown = 80

// quoted returns text from the file the way a message shows it: in quotes,
// with every character escaped that a terminal could obey, and cut after
// its first longestValueShown characters, so that a long value does not
// bury the message.
func quoted(text string) string {
	if characters := []rune(text); len(characters) > longestValueShown {
		return fmt.Sprintf("%s and %d more characters", strconv.Quote(string(characters[:longestValueShown])), len(characters)-longestValueShown)
	}
	return strconv.Quote(text)
}

// String returns the problem as "line N: message" when a line is available.
func (p Problem) String() string {
	if p.Line == 0 {
		return p.Message
	}
	return fmt.Sprintf("line %d: %s", p.Line, p.Message)
}

// InvalidError holds the problems Parse reports for an invalid definition,
// in line order. A problem with the schema version is reported alone.
type InvalidError struct {
	Problems []Problem
}

func (e *InvalidError) Error() string {
	problems := make([]string, len(e.Problems))
	for i, problem := range e.Problems {
		problems[i] = problem.String()
	}
	return "not a valid definition: " + strings.Join(problems, "; ")
}
