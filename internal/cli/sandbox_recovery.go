package cli

import (
	"errors"
	"fmt"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
	"github.com/grauzone-labs/prompt-jail/internal/sandbox"
)

const unknownBackendAdvice = `Run "prompt-jail backend list" and check the recorded backend against a trusted backup.`

const lockLocationAdvice = `Run "prompt-jail list --help" to locate the state directory containing .lock`

func withRecovery(err error, name backend.SandboxName) error {
	var recovery *sandbox.RecoveryError
	if !errors.As(err, &recovery) {
		return err
	}
	var advice string
	switch recovery.Next {
	case sandbox.VerifyIdentity:
		advice = `Run "prompt-jail list --help" for the identity checks before making changes`
	case sandbox.LocateLock:
		advice = lockLocationAdvice
	case sandbox.CheckStatus:
		advice = `Run "prompt-jail list" to check the status before retrying`
	case sandbox.RetryStart:
		advice = fmt.Sprintf(`Once the cause is resolved, run "prompt-jail start %s" to retry`, name)
	case sandbox.RetryStop:
		advice = fmt.Sprintf(`Run "prompt-jail stop %s" to try stopping it again`, name)
	case sandbox.RetryDelete:
		advice = fmt.Sprintf(`Run "prompt-jail delete %s" again after checking the identifier`, name)
	case sandbox.RetryCleanup:
		advice = fmt.Sprintf(`Run "prompt-jail delete %s --volumes" to retry cleanup`, name)
	default:
		return err
	}
	return fmt.Errorf("%w. %s", err, advice)
}
