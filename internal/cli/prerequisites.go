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

var (
	errPrerequisitesUnmet   = withCode(codePrerequisitesUnmet, errors.New("some prerequisites are unmet"))
	errNoPrerequisiteChecks = withCode(codeNoChecks, errors.New("this version has no prerequisite checks"))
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

func backendCommand(command, name string) string {
	line := "prompt-jail " + command
	if name != "" {
		line += " --backend " + name
	}
	return line
}

// noChecksError records the selection, so scripts can find the relevant
// help even though the original text diagnostic has no second line.
type noChecksError struct {
	command string
	backend string
}

func (e *noChecksError) Unwrap() error { return errNoPrerequisiteChecks }

func (e *noChecksError) Error() string {
	message := errNoPrerequisiteChecks.Error()
	if e.backend != "" {
		message += " for " + e.backend
	}
	return message
}

var _ diagnosticError = (*noChecksError)(nil)

func (e *noChecksError) completeDiagnostic(format outputFormat, problem *diagnostic) {
	if format == formatJSON {
		problem.Details = append(problem.Details, e.helpHint())
	}
}

func (e *noChecksError) helpHint() string {
	return fmt.Sprintf("See %q.", helpCommand(backendCommand(e.command, e.backend)))
}

func (e *noChecksError) confirmationFailure() error {
	return confirmationRequired("setup cannot ask for confirmation in JSON mode",
		fmt.Sprintf("This version has no prerequisite checks for %s, so --dry-run and --yes would both return no_checks.", e.backend),
		e.helpHint())
}

func noChecksGuidance(command string) string {
	return fmt.Sprintf("For help with prerequisites, run %q.", helpCommand(command))
}

func noChecksForBackend(name string) string {
	return fmt.Sprintf("No prerequisite checks for %s.", name)
}

// hasChecks reports whether the selection includes any checks, without
// running them. Workstation checks apply to every selection.
func (registry prerequisiteRegistry) hasChecks(selected ...backendRegistration) bool {
	if len(registry.shared) != 0 {
		return true
	}
	for _, b := range selected {
		if len(b.Prerequisites) != 0 {
			return true
		}
	}
	return false
}

const noChecksReadiness = "This version has no prerequisite checks, so readiness is unknown."

// noChecksHelp explains the no-checks hint without running checks for help.
func noChecksHelp(registry prerequisiteRegistry) (explanation, installation string) {
	if registry.hasChecks(registry.backends...) {
		return "", ""
	}
	explanation = `

The readiness column in "prompt-jail backend list" shows whether this
workstation meets each backend's prerequisites.
` + noChecksReadiness
	guides := map[string]string{
		"podman":  "https://podman.io/docs/installation",
		"wslc":    "https://learn.microsoft.com/en-us/windows/wsl/wsl-container",
		"proxmox": "https://www.proxmox.com/en/products/proxmox-virtual-environment/requirements",
	}
	var links strings.Builder
	for _, b := range registry.backends {
		if url := guides[b.Name]; url != "" {
			fmt.Fprintf(&links, "\n  %s\n    %s", terminal.Line(b.Description), url)
		}
	}
	if links.Len() > 0 {
		explanation += `
See "Installation guides" below for official documentation.`
		installation = "\n\nInstallation guides:" + links.String()
	}
	return explanation, installation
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
