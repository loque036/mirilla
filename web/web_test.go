package web

import (
	"encoding/json"
	"testing"
)

// Every language must have exactly the same texts as English.
func TestLanguagesAreComplete(t *testing.T) {
	load := func(name string) map[string]string {
		b, err := Files.ReadFile("i18n/" + name)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]string
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return m
	}
	en := load("en.json")
	entries, _ := Files.ReadDir("i18n")
	for _, e := range entries {
		m := load(e.Name())
		for k := range en {
			if m[k] == "" {
				t.Errorf("%s: %q is missing", e.Name(), k)
			}
		}
		for k := range m {
			if en[k] == "" {
				t.Errorf("%s: %q is not in en.json", e.Name(), k)
			}
		}
	}
}
