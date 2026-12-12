package cli

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
	"github.com/grauzone-labs/prompt-jail/internal/backend/fake"
)

func TestStartAndStopUpdateTheObservedStatus(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	if got := sandboxCLI(t, dir, adapter, "", "create", "demo", "--backend", "podman"); got.exitCode != 0 ||
		!strings.Contains(got.stdout, `Created stopped sandbox demo`) || !strings.Contains(got.stdout, `Run "prompt-jail start demo"`) {
		t.Fatalf("create = %+v, want the stopped state and next command", got)
	}
	for _, step := range []struct{ command, status string }{{"start", "running"}, {"stop", "stopped"}} {
		for range 2 {
			got := sandboxCLI(t, dir, adapter, "", step.command, "demo")
			if got.exitCode != 0 || !strings.HasSuffix(got.stdout, " is "+step.status+".\n") {
				t.Fatalf("%s = %+v, want the final state %q", step.command, got, step.status)
			}
			listed := sandboxCLI(t, dir, adapter, "", "list", "--output", "json")
			if listed.exitCode != 0 || !strings.Contains(listed.stdout, `"status":"`+step.status+`"`) {
				t.Fatalf("list after %s = %+v, want %s", step.command, listed, step.status)
			}
		}
	}
	listed := sandboxCLI(t, dir, nil, "", "list", "--output", "json")
	if listed.exitCode != 0 || !strings.Contains(listed.stdout, `"status":"unknown"`) {
		t.Fatalf("list without an adapter = %+v, want unknown", listed)
	}
	text := sandboxCLI(t, dir, nil, "", "list")
	if text.exitCode != 0 || !strings.Contains(text.stdout, "Look up identifier") {
		t.Errorf("list without an adapter = %+v, want a hint for unknown status", text)
	}
}

type unverifiedNetwork struct{ backend.Backend }

func (b unverifiedNetwork) Status(ctx context.Context, id backend.ID) (backend.Status, error) {
	status, err := b.Backend.Status(ctx, id)
	if status.Running {
		status.Network = backend.Network{}
	}
	return status, err
}

func TestStartStopsASandboxWhoseNetworkFailsVerification(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	created := sandboxCLI(t, dir, adapter, "", "create", "demo", "--backend", "podman")
	if created.exitCode != 0 {
		t.Fatalf("create = %+v", created)
	}
	started := sandboxCLI(t, dir, unverifiedNetwork{adapter}, "", "start", "demo")
	if started.exitCode != 1 || !strings.Contains(started.stderr, "the sandbox is stopped: the network check failed for sandbox") || !strings.Contains(started.stderr, "Check the backend's network setup.") {
		t.Fatalf("start = %+v, want stop outcome followed by the network check failure and guidance", started)
	}
	listed := sandboxCLI(t, dir, adapter, "", "list", "--output", "json")
	if listed.exitCode != 0 || !strings.Contains(listed.stdout, `"status":"stopped"`) {
		t.Fatalf("list after failed verification = %+v, want stopped", listed)
	}
}

type refusingStart struct{ backend.Backend }

func (refusingStart) Start(context.Context, backend.ID, backend.SandboxName) error {
	return errors.New("the backend refused to start the sandbox")
}

func TestStartFailureReportsTheStoppedStateAndRetryCommand(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	id := createTestSandbox(t, dir, adapter)
	got := sandboxCLI(t, dir, refusingStart{adapter}, "", "start", "demo")
	if got.exitCode != 1 || got.stdout != "" || !strings.Contains(got.stderr, `could not start sandbox "demo": the sandbox is stopped`) || !strings.Contains(got.stderr, `run "prompt-jail start demo" to retry`) {
		t.Errorf("start = %+v, want the stopped state and retry command", got)
	}
	if status, err := adapter.Status(t.Context(), id); err != nil || status.Running {
		t.Errorf("backend status = %+v, %v, want stopped", status, err)
	}
}

type unsuitableNetwork struct {
	backend.Backend
	started bool
}

func (b *unsuitableNetwork) Status(ctx context.Context, id backend.ID) (backend.Status, error) {
	status, err := b.Backend.Status(ctx, id)
	status.Network = backend.Network{}
	return status, err
}

func (b *unsuitableNetwork) Start(ctx context.Context, id backend.ID, expected backend.SandboxName) error {
	b.started = true
	return b.Backend.Start(ctx, id, expected)
}

func TestStartRefusesAnInvalidNetworkBeforeCallingBackendStart(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	createTestSandbox(t, dir, adapter)
	invalid := &unsuitableNetwork{Backend: adapter}
	started := sandboxCLI(t, dir, invalid, "", "start", "demo")
	if started.exitCode != 1 || !strings.Contains(started.stderr, "the sandbox is stopped: the network check failed for sandbox") || invalid.started {
		t.Fatalf("start = %+v, backend Start called %t, want refusal before Start", started, invalid.started)
	}
}

func TestStartStopAndDeleteRefuseARecordThatDoesNotMatchTheBackendIdentity(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	id := createTestSandbox(t, dir, adapter)
	if started := sandboxCLI(t, dir, adapter, "", "start", "demo"); started.exitCode != 0 {
		t.Fatalf("start = %+v", started)
	}
	for _, args := range [][]string{{"start", "demo"}, {"stop", "demo"}, {"delete", "demo", "--volumes"}} {
		got := sandboxCLI(t, dir, differentIdentity{adapter}, "yes\n", args...)
		if got.exitCode != 1 || !strings.Contains(got.stderr, `identity mismatch for sandbox "demo"`) || strings.Contains(got.stderr, "private-") || !strings.Contains(got.stderr, string(id)) {
			t.Errorf("%q = %+v, want the backend identity refusal", args, got)
		}
		if !strings.Contains(got.stderr, "prompt-jail list --help") || strings.Contains(got.stderr, "to check the status before retrying") {
			t.Errorf("%v should point to the identity checks: %s", args, got.stderr)
		}
		if args[0] == "delete" && !strings.Contains(got.stderr, "Deletion stopped before changing the sandbox or its record") {
			t.Errorf("delete = %+v, want the refusal to explain that the record and sandbox were kept", got)
		}
	}
	status, err := adapter.Status(t.Context(), id)
	if err != nil || !status.Running {
		t.Errorf("sandbox after refusals = %+v, %v, want running", status, err)
	}
	if _, present := adapter.VolumeName(id); !present {
		t.Errorf("volume for %s was removed despite the identity mismatch", id)
	}
}

type replacedAfterStart struct {
	backend.Backend
	stopCalled bool
	startErr   error
}

func (b *replacedAfterStart) Start(ctx context.Context, id backend.ID, expected backend.SandboxName) error {
	if err := b.Backend.Start(ctx, id, expected); err != nil {
		return err
	}
	return b.startErr
}

func (b *replacedAfterStart) Status(ctx context.Context, id backend.ID) (backend.Status, error) {
	status, err := b.Backend.Status(ctx, id)
	if status.Running {
		status.Name = "replacement"
	}
	return status, err
}

func (b *replacedAfterStart) Stop(ctx context.Context, id backend.ID, expected backend.SandboxName) error {
	b.stopCalled = true
	return b.Backend.Stop(ctx, id, expected)
}

func TestStartDoesNotStopAReplacementAfterAnIdentityMismatch(t *testing.T) {
	for _, startErr := range []error{nil, errors.New("start failed"), context.Canceled} {
		dir := filepath.Join(t.TempDir(), "state")
		adapter := &replacedAfterStart{Backend: fake.New("podman"), startErr: startErr}
		createTestSandbox(t, dir, adapter)
		got := sandboxCLI(t, dir, adapter, "", "start", "demo")
		if got.exitCode != 1 || adapter.stopCalled || !strings.Contains(got.stderr, "prompt-jail list --help") || !strings.Contains(got.stderr, "identity mismatch") || !strings.Contains(got.stderr, "may still be running") {
			t.Errorf("start error %v: got %+v, stop called = %t, want a warning and no stop on the replacement", startErr, got, adapter.stopCalled)
		}
	}
}

type ineffectiveStop struct{ unverifiedNetwork }

func (ineffectiveStop) Stop(context.Context, backend.ID, backend.SandboxName) error { return nil }

func TestFailedStartReportsIfCleanupLeavesTheSandboxRunning(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	createTestSandbox(t, dir, adapter)
	got := sandboxCLI(t, dir, ineffectiveStop{unverifiedNetwork{adapter}}, "", "start", "demo")
	if got.exitCode != 1 || !strings.Contains(got.stderr, "still running") || !strings.Contains(got.stderr, "prompt-jail stop demo") || strings.Contains(got.stderr, "is stopped") {
		t.Errorf("failed start with ineffective cleanup: %+v", got)
	}
}

type unavailableAfterStop struct {
	unverifiedNetwork
	stopped  bool
	mismatch bool
}

func (b *unavailableAfterStop) Stop(ctx context.Context, id backend.ID, name backend.SandboxName) error {
	if err := b.Backend.Stop(ctx, id, name); err != nil {
		return err
	}
	b.stopped = true
	return nil
}

func (b *unavailableAfterStop) Status(ctx context.Context, id backend.ID) (backend.Status, error) {
	if b.stopped {
		if b.mismatch {
			return differentIdentity{b.Backend}.Status(ctx, id)
		}
		return backend.Status{}, errors.New("private status failure")
	}
	return b.unverifiedNetwork.Status(ctx, id)
}

func TestMismatchDuringStopVerificationPointsToIdentityChecks(t *testing.T) {
	for _, command := range []string{"stop", "start"} {
		dir := filepath.Join(t.TempDir(), "state")
		adapter := fake.New("podman")
		createTestSandbox(t, dir, adapter)
		b := &unavailableAfterStop{unverifiedNetwork: unverifiedNetwork{adapter}, mismatch: true}
		got := sandboxCLI(t, dir, b, "", command, "demo")
		if !b.stopped || got.exitCode != 1 || !strings.Contains(got.stderr, "prompt-jail list --help") || strings.Contains(got.stderr, "private-") {
			t.Errorf("%s: %+v", command, got)
		}
	}
}

func TestFailedStartReportsUnverifiedCleanupWithoutPrivateDetails(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	adapter := fake.New("podman")
	createTestSandbox(t, dir, adapter)
	b := &unavailableAfterStop{unverifiedNetwork: unverifiedNetwork{adapter}}
	got := sandboxCLI(t, dir, b, "", "start", "demo")
	if !b.stopped || got.exitCode != 1 || !strings.Contains(got.stderr, "may still be running") || !strings.Contains(got.stderr, "prompt-jail list") || strings.Contains(got.stderr, "private status failure") {
		t.Errorf("unverified cleanup: %+v", got)
	}
}

func TestStopChecksTheFinalStateBeforeReportingSuccess(t *testing.T) {
	for _, tc := range []struct{ label, want string }{
		{"ineffective", "still running"},
		{"unverified", "may still be running"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "state")
			b := fake.New("podman")
			createTestSandbox(t, dir, b)
			if got := sandboxCLI(t, dir, b, "", "start", "demo"); got.exitCode != 0 {
				t.Fatal(got.stderr)
			}
			var adapter backend.Backend = ineffectiveStop{unverifiedNetwork{b}}
			if tc.label == "unverified" {
				adapter = &unavailableAfterStop{unverifiedNetwork: unverifiedNetwork{b}}
			}
			got := sandboxCLI(t, dir, adapter, "", "stop", "demo", "--output", "json")
			if got.exitCode != 1 || got.stdout != "" || !strings.Contains(got.stderr, tc.want) || strings.Contains(got.stderr, "private status failure") {
				t.Errorf("stop = %+v", got)
			}
		})
	}
}

type privateNetworkReport struct {
	backend.Backend
	afterStart bool
}

func (b privateNetworkReport) Status(ctx context.Context, id backend.ID) (backend.Status, error) {
	status, err := b.Backend.Status(ctx, id)
	if status.Running == b.afterStart {
		const private backend.Peer = "private-peer-name\n"
		if b.afterStart {
			status.Network.Outbound = []backend.Peer{private, private}
		} else {
			status.Network.AgentContainerPeers = []backend.Peer{private}
		}
	}
	return status, err
}

func TestStartKeepsBackendPeerNamesOutOfNetworkErrors(t *testing.T) {
	for _, afterStart := range []bool{false, true} {
		dir := filepath.Join(t.TempDir(), "state")
		b := fake.New("podman")
		id := createTestSandbox(t, dir, b)
		got := sandboxCLI(t, dir, privateNetworkReport{b, afterStart}, "", "start", "demo", "--output", "json")
		if got.exitCode != 1 || got.stdout != "" || strings.Contains(got.stderr, "private-peer-name") ||
			!strings.Contains(got.stderr, "network check failed") || !strings.Contains(got.stderr, "gateway") {
			t.Errorf("network failure afterStart=%t: %+v", afterStart, got)
		}
		if status, err := b.Status(t.Context(), id); err != nil || status.Running {
			t.Errorf("sandbox after network failure afterStart=%t: %+v, %v", afterStart, status, err)
		}
	}
}

type transientMismatch struct {
	backend.Backend
	reported bool
}

func (b *transientMismatch) Status(ctx context.Context, id backend.ID) (backend.Status, error) {
	status, err := b.Backend.Status(ctx, id)
	if status.Running && !b.reported {
		b.reported = true
		status.Name = "unexpected"
	}
	return status, err
}

func TestStartStopsOnlyAfterCleanupConfirmsIdentityAgain(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	b := &transientMismatch{Backend: fake.New("podman")}
	id := createTestSandbox(t, dir, b)
	got := sandboxCLI(t, dir, b, "", "start", "demo")
	if got.exitCode != 1 || !strings.Contains(got.stderr, "identity mismatch") || !strings.Contains(got.stderr, "sandbox is stopped") {
		t.Errorf("expected failed startup and confirmed stop: %+v", got)
	}
	if status, err := b.Status(t.Context(), id); err != nil || status.Running {
		t.Errorf("sandbox left running after its identity was reconfirmed: %+v, %v", status, err)
	}
}

func TestStartStopReportVerifiedStatusOnlyOnSuccess(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	b := fake.New("podman")
	createTestSandbox(t, dir, b)
	for _, step := range []struct{ action, status string }{{"start", "running"}, {"stop", "stopped"}} {
		args := []string{step.action, "demo", "--output", "json"}
		preview := sandboxCLI(t, dir, b, "", append(args, "--dry-run")...)
		if preview.exitCode != 0 || strings.Contains(preview.stdout, `"status":`) {
			t.Errorf("preview must not claim an outcome: %+v", preview)
		}
		for range 2 {
			got := sandboxCLI(t, dir, b, "", args...)
			if got.exitCode != 0 || !strings.Contains(got.stdout, `"status":"`+step.status+`"`) {
				t.Errorf("want %s after %s: %+v", step.status, step.action, got)
			}
		}
	}
}

type failedStop struct {
	backend.Backend
	stops     bool
	stopErr   error
	statusErr error
	attempted bool
}

func (b *failedStop) Stop(ctx context.Context, id backend.ID, name backend.SandboxName) error {
	b.attempted = true
	if b.stops {
		if err := b.Backend.Stop(ctx, id, name); err != nil {
			return err
		}
	}
	return b.stopErr
}

func (b *failedStop) Status(ctx context.Context, id backend.ID) (backend.Status, error) {
	if b.attempted && b.statusErr != nil {
		return backend.Status{}, b.statusErr
	}
	return b.Backend.Status(ctx, id)
}

func TestFailedStopReportsObservedStateAndSafeNextStep(t *testing.T) {
	privateFailure := errors.New("private stop failure")
	for _, tc := range []struct {
		name               string
		stops              bool
		stopErr, statusErr error
		outcome, advice    string
	}{
		{"running", false, privateFailure, nil, "still running", "prompt-jail stop demo"},
		{"stopped", true, privateFailure, nil, "sandbox is stopped", "prompt-jail list"},
		{"unknown", false, privateFailure, errors.New("private status failure"), "may still be running", "prompt-jail list"},
		{"explicit fallback text", false, fallbackTextDiagnostic{}, nil, "no public diagnostic available", "prompt-jail stop demo"},
		{"public stop error", false, safeDiagnostic{}, nil, "backend offline", "prompt-jail stop demo"},
		{"public status error", false, privateFailure, safeDiagnostic{}, "backend offline", "prompt-jail list"},
		{"replaced", false, privateFailure, backend.ErrIdentityMismatch, "may still be running", "prompt-jail list --help"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "state")
			adapter := fake.New("podman")
			createTestSandbox(t, dir, adapter)
			if got := sandboxCLI(t, dir, adapter, "", "start", "demo"); got.exitCode != 0 {
				t.Fatal(got)
			}
			b := &failedStop{Backend: adapter, stops: tc.stops, stopErr: tc.stopErr, statusErr: tc.statusErr}
			got := sandboxCLI(t, dir, b, "", "stop", "demo", "--output", "json")
			if tc.stopErr == privateFailure && !strings.Contains(got.stderr, "backend reported an error") {
				t.Errorf("stop failure must be clear even without a public diagnostic: %s", got.stderr)
			}
			if strings.Contains(got.stderr, "retry..") || strings.Contains(got.stderr, "the backend reported an error (") || strings.Count(got.stderr, "no public diagnostic") > 1 {
				t.Errorf("nested or repeated stop diagnostic: %s", got.stderr)
			}
			if got.exitCode != 1 || got.stdout != "" || strings.Contains(got.stderr, "private") || !strings.Contains(got.stderr, tc.outcome) || !strings.Contains(got.stderr, tc.advice) {
				t.Errorf("want %q and %q after failure: %+v", tc.outcome, tc.advice, got)
			}
		})
	}
}
