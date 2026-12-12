package sandbox

import (
	"strings"
	"testing"
)

func TestDamagedRecordRecoveryDependsOnWhatTheFileStores(t *testing.T) {
	for _, ref := range []bool{false, true} {
		problem := RecordError{Kind: RecordDamaged, reference: ref}
		advice := problem.RepairSteps()
		for _, step := range advice {
			if len(step) > 78 {
				t.Errorf("recovery step exceeds 80 columns including indentation: %s", step)
			}
		}
		steps := strings.Join(advice, " ")
		if strings.Contains(steps, "Check both labels") != ref || strings.Contains(steps, "move the damaged record") == ref {
			t.Errorf("wrong recovery for %s: %s", problem.Label(), steps)
		}
		if ref && (!strings.Contains(steps, "each damaged reference") || !strings.Contains(steps, "remove the file only")) {
			t.Errorf("wrong recovery for %s: %s", problem.Label(), steps)
		}
	}
}
