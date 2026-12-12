package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/grauzone-labs/prompt-jail/internal/backend"
	"github.com/grauzone-labs/prompt-jail/internal/terminal"
)

type prerequisiteRegistry struct {
	backends []backendRegistration
	shared   []backend.PrerequisiteCheck
}

// statusError is a report status for a check that could not determine the
// prerequisite's status. It never produces a setup action.
const statusError = "error"

// A backend can lack checks of its own even when shared checks ran.
const noBackendChecks = "No checks are available for this backend."

const noChecksMessage = "this version has no prerequisite checks"

var (
	errPrerequisitesUnmet   = withCode(codePrerequisitesUnmet, errors.New("some prerequisites are unmet"))
	errNoPrerequisiteChecks = withCode(codeNoChecks, errors.New(noChecksMessage))
	errInspectionFailed     = withCode(codeCheckFailed, errors.New("could not determine the status of some prerequisites"))
)

// checkFailureGuidance refers to the failed checks above the summary
// in doctor, setup previews and completed setup reports.
func checkFailureGuidance(code errorCode) reportGuidance {
	if code == codeCheckFailed {
		return reportGuidance{textReference: "See the details above"}
	}
	return reportGuidance{}
}

// backendCommand builds a command line for one backend or the default selection.
func backendCommand(command, name string) string {
	line := "prompt-jail " + command
	if name != "" {
		line += " --backend " + name
	}
	return line
}

// newNoChecksError includes the backend name for a single selection.
func newNoChecksError(name string) error {
	if name == "" {
		return errNoPrerequisiteChecks
	}
	return fmt.Errorf("%w for %s", errNoPrerequisiteChecks, name)
}

// noPlanToApprove explains why neither --yes nor --dry-run can produce a plan.
func noPlanToApprove(name string) error {
	return confirmationRequired("setup cannot ask for confirmation in JSON mode",
		fmt.Sprintf("%s for %s, so --dry-run and --yes would both return %s.",
			capitalised(noChecksMessage), name, errorCodes[codeNoChecks].name),
		fmt.Sprintf("See %q.", helpCommand("prompt-jail setup")))
}

// hasOwnChecks excludes the shared workstation checks. A backend
// without its own checks always has unknown readiness.
func (b backendRegistration) hasOwnChecks() bool {
	return len(b.Prerequisites) != 0
}

// hasApplicableChecks reports whether doctor or setup can run any check
// for this selection. Shared workstation checks apply to every selection.
func (registry prerequisiteRegistry) hasApplicableChecks(selected ...backendRegistration) bool {
	if len(registry.shared) != 0 {
		return true
	}
	for _, b := range selected {
		if b.hasOwnChecks() {
			return true
		}
	}
	return false
}

const readinessHelp = `

The readiness column in "prompt-jail backend list" shows whether this
workstation meets each backend's prerequisites.`

const manualChecksHelp = `

Check prerequisites by hand using the software vendor's documentation.
Compare your operating system, software versions and settings with the
requirements for your backend.`

// exampleNotice introduces the examples only when no checks can run.
func (registry prerequisiteRegistry) exampleNotice() string {
	if registry.hasApplicableChecks(registry.backends...) {
		return ""
	}
	return "  # These examples exit 1 without running checks or making changes.\n\n"
}

// checkGuidance explains readiness and manual checks in doctor and setup help.
func (registry prerequisiteRegistry) checkGuidance() string {
	help := readinessHelp
	if note := registry.readinessNote(); note != "" {
		help += "\n\n" + terminal.Line(note) + manualChecksHelp
	}
	return help
}

// readinessNote explains which backends lack their own prerequisite checks.
func (registry prerequisiteRegistry) readinessNote() string {
	if !registry.hasApplicableChecks(registry.backends...) {
		return capitalised(noChecksMessage) + ", so readiness is unknown."
	}
	var withoutOwnChecks []string
	for _, registered := range registry.backends {
		if !registered.hasOwnChecks() {
			withoutOwnChecks = append(withoutOwnChecks, registered.Name)
		}
	}
	if len(withoutOwnChecks) == 0 {
		return ""
	}
	prefix := "No prerequisite checks are available for "
	if len(registry.shared) != 0 {
		prefix = "Only shared workstation checks apply to "
	}
	return prefix + strings.Join(withoutOwnChecks, ", ") + "."
}

// inspect returns one backend report per selection, in the same order,
// including an empty report for each backend that has no checks.
func (registry prerequisiteRegistry) inspect(ctx context.Context, selected []backendRegistration) prerequisiteReport {
	report := prerequisiteReport{
		Shared:   checkPrerequisites(ctx, registry.shared),
		Backends: make([]backendReport, 0, len(selected)),
	}
	for _, registered := range selected {
		findings := checkPrerequisites(ctx, registered.Prerequisites)
		report.Backends = append(report.Backends, backendReport{Backend: registered.Name, Checks: findings})
	}
	return report
}

type prerequisiteReport struct {
	Shared   prerequisiteFindings `json:"shared"`
	Backends []backendReport      `json:"backends"`
}

type backendReport struct {
	Backend string               `json:"backend"`
	Checks  prerequisiteFindings `json:"checks"`
}

func (r prerequisiteReport) text() string {
	var sections []string
	if len(r.Shared) > 0 {
		sections = append(sections, "Shared prerequisite checks\n"+r.Shared.text())
	}
	for _, report := range r.Backends {
		heading := "Prerequisite checks for " + terminal.Line(report.Backend)
		if len(report.Checks) == 0 {
			sections = append(sections, heading+"\n"+noBackendChecks)
			continue
		}
		sections = append(sections, heading+"\n"+report.Checks.text())
	}
	return strings.Join(sections, "\n\n")
}

func (r prerequisiteReport) findings() prerequisiteFindings {
	findings := append(prerequisiteFindings{}, r.Shared...)
	for _, report := range r.Backends {
		findings = append(findings, report.Checks...)
	}
	return findings
}

type prerequisiteFinding struct {
	Name           string `json:"name"`
	Status         string `json:"status"`
	Reason         string `json:"reason"`
	Fix            string `json:"fix"`
	RestartPending bool   `json:"restart_pending,omitempty"`
	repair         *backend.PrerequisiteRepair
}

type prerequisiteFindings []prerequisiteFinding

func checkPrerequisites(ctx context.Context, checks []backend.PrerequisiteCheck) prerequisiteFindings {
	names := make(map[string]int, len(checks))
	for _, check := range checks {
		names[check.Name]++
	}
	findings := make(prerequisiteFindings, 0, len(checks))
	for _, check := range checks {
		if names[check.Name] > 1 && strings.TrimSpace(check.Name) != "" {
			findings = append(findings, failedCheck(check.Name, errors.New("multiple checks have this name")))
			continue
		}
		findings = append(findings, runPrerequisiteCheck(ctx, check))
	}
	return findings
}

func runPrerequisiteCheck(ctx context.Context, check backend.PrerequisiteCheck) prerequisiteFinding {
	if strings.TrimSpace(check.Name) == "" {
		return failedCheck(check.Name, errors.New("invalid prerequisite check: name is empty"))
	}
	if check.Run == nil {
		return failedCheck(check.Name, errors.New("invalid prerequisite check: Run is missing"))
	}
	if err := ctx.Err(); err != nil {
		return failedCheck(check.Name, err)
	}
	observed, err := check.Run(ctx)
	if err != nil {
		return failedCheck(check.Name, err)
	}
	if err := observed.Validate(); err != nil {
		return failedCheck(check.Name, fmt.Errorf("invalid check result: %w", err))
	}
	finding := prerequisiteFinding{Name: check.Name, Status: string(observed.Status), Reason: observed.Reason, Fix: observed.Fix}
	if observed.Repair != nil {
		repair := *observed.Repair
		finding.repair = &repair
	}
	return finding
}

func failedCheck(name string, err error) prerequisiteFinding {
	if strings.TrimSpace(name) == "" {
		name = "(unnamed check)"
	}
	return prerequisiteFinding{Name: name, Status: statusError, Reason: err.Error()}
}

func (finding prerequisiteFinding) unmet() bool {
	return finding.Status == string(backend.PrerequisiteMissing) || finding.Status == string(backend.PrerequisiteOutdated)
}

func (findings prerequisiteFindings) hasAvailableRepair() bool {
	for _, finding := range findings {
		if finding.availableRepair() {
			return true
		}
	}
	return false
}

func (finding prerequisiteFinding) availableRepair() bool {
	return finding.repair != nil && !finding.RestartPending
}

func (findings prerequisiteFindings) inspectionFailure() error {
	for _, finding := range findings {
		if finding.Status == statusError {
			return errInspectionFailed
		}
	}
	return nil
}

func (findings prerequisiteFindings) text() string {
	var b strings.Builder
	for i, finding := range findings {
		if i > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "%s: %s", terminal.Line(finding.Name), strings.ToUpper(finding.Status))
		if finding.RestartPending {
			b.WriteString(" (restart pending)")
		}
		if finding.Status == statusError {
			fmt.Fprintf(&b, "\n  Error: %s", terminal.Line(finding.Reason))
			continue
		}
		fmt.Fprintf(&b, "\n  Reason: %s", terminal.Line(finding.Reason))
		if finding.RestartPending {
			continue
		}
		switch {
		case finding.Fix != "":
			fmt.Fprintf(&b, "\n  Fix: %s", terminal.Line(finding.Fix))
		case finding.Status == string(backend.PrerequisiteOK):
			b.WriteString("\n  Fix: No fix needed.")
		}
	}
	return b.String()
}
