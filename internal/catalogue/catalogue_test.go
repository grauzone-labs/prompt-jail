package catalogue

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"testing"
)

func TestCatalogueEntryPreservesDefinitionAndCompanionBytes(t *testing.T) {
	const yaml = "schema: 1\r\nkind: module\r\nname: test-module\r\nversion: '1'\r\n" +
		"description: Test module with files\r\nsteps:\r\n  - files:\r\n" +
		"      - from: data.bin\r\n        to: /etc/data.bin\r\n" +
		"      - from: empty\r\n        to: /etc/empty\r\n"
	document, err := json.Marshal(map[string]any{
		"schema":  1,
		"version": 2,
		"definitions": []any{map[string]any{
			"yaml": yaml,
			"files": map[string]string{
				"data.bin": "AP8K",
				"empty":    "",
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := parse(document, "embedded")
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Definitions) != 1 {
		t.Fatalf("got %d definitions, want one", len(snapshot.Definitions))
	}
	entry := snapshot.Definitions[0]
	if entry.YAML() != yaml || entry.Digest() != sha256.Sum256([]byte(yaml)) {
		t.Fatalf("definition text or digest changed: %q, %x", entry.YAML(), entry.Digest())
	}
	want := []byte{0, 255, 10}
	data, ok := entry.File("data.bin")
	if !ok || !bytes.Equal(data, want) {
		t.Fatalf("data.bin = %v, %t, want %v", data, ok, want)
	}
	data[0] = 42
	if again, _ := entry.File("data.bin"); !bytes.Equal(again, want) {
		t.Errorf("writing to a returned file changed the verified copy: %v", again)
	}
	if empty, ok := entry.File("empty"); !ok || len(empty) != 0 {
		t.Errorf("empty = %v, %t, want a present file with no bytes", empty, ok)
	}
}
