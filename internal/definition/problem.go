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
	// Message says what is wrong and how to put it right when possible.
	// It may quote text from the file or omit text that could hold credentials.
	Message string
}

// longestValueShown is how many characters of a value from the file a
// message shows.
const longestValueShown = 80

// omittedValue stands in place of text that might contain credentials.
const omittedValue = "[value omitted to protect credentials]"

// couldContainAddressCredentials recognises text with a colon anywhere
// before an "@", even without a scheme. An "@" alone is also used in
// package names and paths.
func couldContainAddressCredentials(text string) bool {
	_, afterColon, _ := strings.Cut(text, ":")
	return strings.ContainsRune(afterColon, '@')
}

// quotedAddress hides a rejected address containing an "@", even without a
// scheme or after an apparent path separator. A malformed address can put a
// separator inside its credentials, so splitting it might expose them.
// The boolean reports whether the address was omitted.
func quotedAddress(address string) (shown string, hidden bool) {
	if strings.ContainsRune(address, '@') {
		return omittedValue, true
	}
	return quoted(address), false
}

// quoted formats a value for a diagnostic. It hides possible address
// credentials before applying the display limit. Other text is quoted
// and escaped, and long values are cut after longestValueShown
// characters so they do not bury the message.
func quoted(text string) string {
	shown, _ := quotedValue(text)
	return shown
}

// quotedValue also reports whether the value was hidden.
func quotedValue(text string) (shown string, hidden bool) {
	if couldContainAddressCredentials(text) {
		return omittedValue, true
	}
	if characters := []rune(text); len(characters) > longestValueShown {
		return fmt.Sprintf("%s and %d more characters", strconv.Quote(string(characters[:longestValueShown])), len(characters)-longestValueShown), false
	}
	return strconv.Quote(text), false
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
