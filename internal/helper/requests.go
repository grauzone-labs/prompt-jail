//go:build linux && !android && (amd64 || arm64)

package helper

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// A request is one line of words that asks the helper to do something, such
// as "service stop database". The helper answers the way a command does:
// with a result on stdout or a message on stderr, and with an exit status.
// A program reads the answers, so the exit status alone tells it which kind
// of failure it met.
//
// Requests do not depend on how they arrive. Today they arrive through the
// management endpoint only.
//
// To add a request: add its case to answerRequest and its words to
// knownRequests; give a new kind of failure an exit status below; describe
// the request under "Requests" in docs/helper.md; and test it through the
// management endpoint, as the tests in services_test.go do. The test
// TestManagementEndpointRunsNoCommand lists lines that are not requests;
// take the new request out of it if it is there.

// Exit statuses of a request. 0, 1 and 2 mean what the exit codes of
// prompt-jail mean.
const (
	requestDone           = 0 // the request was carried out
	requestFailed         = 1 // the request failed
	requestNotUnderstood  = 2 // the request was not understood; nothing changed
	requestUnknownService = 3 // no service has the name in the request
	requestShuttingDown   = 4 // the helper refuses service start during shutdown
)

// answer is what the helper answers to one request.
type answer struct {
	// stdout is the result, one JSON object on one line; empty unless the
	// request was carried out.
	stdout string
	// stderr is one line that says what went wrong; empty when the request
	// was carried out.
	stderr     string
	exitStatus int
}

// The requests the helper understands. They are all a request can be: the
// helper does not run a request as a command.
const knownRequests = `"service list", "service start <name>" and "service stop <name>"`

// answerRequest carries out one request and returns the answer.
func (s *services) answerRequest(request string) answer {
	words := strings.Fields(request)
	switch {
	case len(words) == 2 && words[0] == "service" && words[1] == "list":
		return done(struct {
			Services []status `json:"services"`
		}{s.list()})
	case len(words) == 3 && words[0] == "service" && words[1] == "start":
		return answerChange(words[2], "started", s.start)
	case len(words) == 3 && words[0] == "service" && words[1] == "stop":
		return answerChange(words[2], "stopped", s.stop)
	}
	return failed(requestNotUnderstood, "request %q not understood: the requests are %s", request, knownRequests)
}

// answerChange starts or stops one service and answers with its state.
func answerChange(name, changed string, change func(name string) (status, error)) answer {
	result, err := change(name)
	switch {
	case errors.Is(err, errUnknownService):
		return failed(requestUnknownService, "no service is called %q; \"service list\" names the services", name)
	case errors.Is(err, errShuttingDown):
		return failed(requestShuttingDown, "service %q could not be %s: %v", name, changed, err)
	case err != nil:
		return failed(requestFailed, "service %q could not be %s: %v", name, changed, err)
	}
	return done(result)
}

// done answers a request that was carried out with its result.
func done(result any) answer {
	encoded, err := json.Marshal(result)
	if err != nil {
		return failed(requestFailed, "the answer could not be written: %v", err)
	}
	return answer{stdout: string(encoded) + "\n", exitStatus: requestDone}
}

// failed answers a request that was not carried out.
func failed(exitStatus int, format string, args ...any) answer {
	return answer{
		stderr:     "prompt-jail-helper: " + harmlessLine(fmt.Sprintf(format, args...)) + "\n",
		exitStatus: exitStatus,
	}
}
