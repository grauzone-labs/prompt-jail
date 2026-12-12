package cli

import (
	"strings"
	"testing"
)

func TestNonemptyBaselineIdentifiesSourceBuild(t *testing.T) {
	result := moduleListResult{
		catalogueInfo: catalogueInfo{Source: embeddedCatalogue, CatalogueVersion: 1},
		Modules:       []listedComponent{{Name: "example", Version: "1"}},
	}
	const notice = "no catalogue server configured"
	if got := result.text(); !strings.Contains(got, notice) {
		t.Errorf("source build with a module omitted %q: %q", notice, got)
	}
	result.ServerConfigured = true
	if got := result.text(); strings.Contains(got, notice) {
		t.Errorf("configured build using the baseline printed %q: %q", notice, got)
	}
}
