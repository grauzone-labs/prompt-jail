package sandbox

import (
	"fmt"
	"io/fs"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// NoNewRecord describes a create blocked before publication.
	NoNewRecord = "No new record was created"

	// UnknownBackendAdvice applies to both listings and blocked changes.
	UnknownBackendAdvice = `Check the recorded backend against a trusted backup of the sandbox record.`

	noBackupAdvice = "If you have no backup, leave the file in place. You can verify ownership, permissions and hard links yourself or ask your local system administrator"

	correctedBuildClause = "Use a corrected build of prompt-jail"

	// CorrectedBuildAdvice applies when an adapter registration is invalid.
	CorrectedBuildAdvice = correctedBuildClause + "."

	// VersionAdvice applies to both records and saved volume references.
	VersionAdvice = "Do not edit the schema version. Try a newer build."

	// NoPublicDiagnostic is the fallback when the adapter has no safe explanation.
	NoPublicDiagnostic = "no public diagnostic available"
)

func nonRegularFileMessage(mode fs.FileMode) string {
	const required = "this path must be a regular file"
	const advice = ". Leave the path unchanged. Check the file type and owner yourself or ask your local system administrator"
	switch {
	case mode&fs.ModeSymlink != 0:
		return required + ". For records and volume references, prompt-jail does not follow symbolic links" + advice
	case mode.IsDir():
		return required + ", but it is a directory" + advice
	case mode&fs.ModeNamedPipe != 0:
		return required + ", but it is a named pipe" + advice
	default:
		return required + advice
	}
}

func adapterDiagnostic(problem AdapterProblem, err error) string {
	switch problem {
	case UnrecognizedBackend:
		return "The recorded backend is unrecognized. " + UnknownBackendAdvice
	case InvalidRegistration, MissingAdapter:
		return DiagnosticSentence(err.Error())
	default:
		return ""
	}
}

// lockDiagnostic gives the same explanation in JSON and text, keeping
// the underlying error lowercase for use in a longer error message.
func lockDiagnostic(err error) string {
	if message := DiagnosticSentence(err.Error()); message != "" {
		return message
	}
	return "Could not check the state store lock."
}

// DiagnosticSentence formats a standalone message for a listing or preview.
func DiagnosticSentence(message string) string {
	if message == "" {
		return ""
	}
	first, size := utf8.DecodeRuneInString(message)
	message = string(unicode.ToUpper(first)) + message[size:]
	if !EndsSentence(message) {
		message += "."
	}
	return message
}

// PunctuateError ends a diagnostic sentence without losing its cause.
func PunctuateError(err error) error {
	if EndsSentence(err.Error()) {
		return err
	}
	return fmt.Errorf("%w.", err)
}

// EndsSentence reports whether a diagnostic has its own final punctuation.
func EndsSentence(message string) bool {
	return strings.HasSuffix(message, ".") || strings.HasSuffix(message, "!") || strings.HasSuffix(message, "?")
}

// Label is the short description used in listings and operation failures.
func (e RecordError) Label() string {
	label := "Read error"
	switch e.Kind {
	case RecordDamaged:
		if e.reference {
			return "Damaged volume reference"
		}
		label = "Damaged record"
	case RecordUnsupportedVersion:
		label = "Unsupported version"
	case RecordUnsafe:
		label = "Unsafe file"
	case RecordPermissionDenied:
		if e.reference {
			return "Cannot read volume reference"
		}
		label = "Cannot read record"
	case RecordChanged:
		if e.reference {
			return "Volume reference changed"
		}
		label = "Record changed"
	}
	return label
}

func (e RecordError) Error() string {
	return fmt.Sprintf("%s: %q: %s", e.Label(), e.Path, e.Message)
}

// ListingDetails keeps the explanation, advice and any lock failure in order.
// Damaged records share advice at the end of the report.
func (e RecordError) ListingDetails() []string {
	message := e.Message
	if (e.Kind == RecordUnsupportedVersion || e.releaseErr != nil) && !EndsSentence(message) {
		message += "."
	}
	details := []string{message}
	if e.Kind == RecordUnsupportedVersion {
		details = append(details, e.RepairSteps()...)
	}
	if e.releaseErr != nil {
		details = append(details, lockDiagnostic(e.releaseErr))
	}
	return details
}

// RepairSteps keeps version mismatches separate from damaged records.
func (e RecordError) RepairSteps() []string {
	if e.Kind == RecordUnsupportedVersion {
		subject := "the record"
		if e.reference {
			subject = "the volume reference"
		}
		return []string{"Keep " + subject + " in place. " + VersionAdvice}
	}
	if e.Kind != RecordDamaged {
		return nil
	}
	if e.reference {
		return []string{
			"Restore each damaged reference from a trusted backup if available.",
			"Check both labels in the restored reference against the backend.",
			"Without a trusted backup, keep the reference while you need its labels.",
			"You can remove the file only when you no longer need its labels.",
			"Removing a local reference leaves backend volumes in place.",
		}
	}
	return []string{
		"Wait for any sandbox changes to finish. Do not delete the original file.",
		"Restore an intact record from a trusted backup if possible.",
		"Otherwise, check the backend. The filename gives only a possible name.",
		"Match the backend's name and identifier labels to the record.",
		"If you cannot identify the sandbox or verify it is gone, leave the file.",
		"Only if both checks pass, move the damaged record outside the state directory.",
		"Moving the file creates no volume reference.",
	}
}
