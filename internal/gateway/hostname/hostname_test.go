package hostname

import "testing"

func TestNormalize(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  string // Empty means the name must be refused.
	}{
		{"Editor.Sandbox.Localhost.", "editor.sandbox.localhost"},
		{"Kiosk.Example", "kiosk.example"},
		{"\u212aiosk.example", ""}, // Lowercasing the Kelvin sign would produce an ASCII k.
		{"editor.example..", ""},
		{"127.1", ""},
		{"example.0X7F", ""},
		{"example.123", ""},
	} {
		got, err := Normalize(tc.input)
		if got != tc.want || (err != nil) != (tc.want == "") {
			t.Errorf("Normalize(%q) = %q, %v, want %q (empty means rejected)", tc.input, got, err, tc.want)
		}
	}
}
