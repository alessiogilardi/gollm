package envfile

import (
	"os"
	"testing"
)

// The example must stay valid and must never contain a real key.
func TestExampleFileIsValidAndEmpty(t *testing.T) {
	f, err := os.Open("../../example.env")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	vars, err := Parse(f)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"GROQ_API_KEY", "GEMINI_API_KEY", "OPENROUTER_API_KEY"} {
		if v, ok := vars[name]; !ok || v != "" {
			t.Errorf("%s = %q (present: %v)", name, v, ok)
		}
	}
}
