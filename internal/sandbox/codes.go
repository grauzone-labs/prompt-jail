package sandbox

// Each Known function lists the codes that can occur in one field.
// The CLI tests check the installed help against those lists, including
// codes that share an explanation or occur in more than one field.

const (
	// ReasonAdapterUnavailable means this build has no usable adapter for the backend.
	ReasonAdapterUnavailable = "adapter_unavailable"
	// ReasonStatusUnverified means a status check failed or could not run.
	ReasonStatusUnverified = "status_unverified"
)

// AdapterProblem describes why this build cannot use a recorded backend.
// An empty value means an adapter is registered, even if a status check fails.
type AdapterProblem string

const (
	MissingAdapter      AdapterProblem = "missing"
	UnrecognizedBackend AdapterProblem = "unrecognized_backend"
	InvalidRegistration AdapterProblem = "invalid_registration"
)

// KnownAdapterProblems lists the possible causes of adapter_unavailable.
func KnownAdapterProblems() []string {
	return []string{string(MissingAdapter), string(UnrecognizedBackend), string(InvalidRegistration)}
}

const (
	// These details distinguish failed checks without exposing backend errors.
	DetailBusy             = "busy"
	DetailLockError        = "lock_error"
	DetailNotFound         = "not_found"
	DetailIdentityMismatch = "identity_mismatch"
	DetailBackendError     = "backend_error"
	DetailCheckTimeout     = "check_timeout"
	DetailCheckSkipped     = "check_skipped"
)

// KnownStatusDetails lists the reasons for failed or skipped checks.
func KnownStatusDetails() []string {
	return []string{DetailBusy, DetailLockError, DetailNotFound, DetailIdentityMismatch,
		DetailBackendError, DetailCheckTimeout, DetailCheckSkipped}
}

// Preview-specific codes supplement the adapter, lock and record codes
// shared with listings.
const (
	BlockNameConflict            = "name_conflict"
	BlockMissingRecord           = "missing_record"
	BlockVolumeReferenceConflict = "volume_reference_conflict"
	StoreUnsafe                  = "store_unsafe"
	StoreUnreadable              = "store_unreadable"
)

// KnownPreviewBlockers lists the blockers other than record error kinds.
// The lock details can block a change as well as a status check.
func KnownPreviewBlockers() []string {
	return []string{ReasonAdapterUnavailable, BlockNameConflict, BlockMissingRecord,
		BlockVolumeReferenceConflict, StoreUnreadable, StoreUnsafe, DetailBusy, DetailLockError}
}

// Record error kinds identify a failed read in a listing or a preview.
const (
	RecordDamaged            = "damaged"
	RecordPermissionDenied   = "permission_denied"
	RecordUnsupportedVersion = "unsupported_version"
	RecordUnsafe             = "unsafe_file"
	RecordChanged            = "changed"
	RecordReadError          = "read_error"
)

// KnownRecordKinds lists the possible values of RecordError.Kind.
func KnownRecordKinds() []string {
	return []string{RecordDamaged, RecordPermissionDenied, RecordUnsupportedVersion,
		RecordUnsafe, RecordChanged, RecordReadError}
}
