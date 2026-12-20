package envfile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	in := `
# a comment
GROQ_API_KEY=abc123
  export GEMINI_API_KEY = spaced value  
QUOTED="has # hash and = sign"
SINGLE='no $expansion'
INLINE=value # trailing comment
EMPTY=
HASH_INSIDE=abc#def
`
	got, err := Parse(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"GROQ_API_KEY":   "abc123",
		"GEMINI_API_KEY": "spaced value",
		"QUOTED":         "has # hash and = sign",
		"SINGLE":         "no $expansion",
		"INLINE":         "value",
		"EMPTY":          "",
		"HASH_INSIDE":    "abc#def",
	}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
}

func TestParseErrorsNameTheLineNotTheContent(t *testing.T) {
	for _, in := range []string{"no equals sign SECRET123", "1BAD=x", "A B=x", `Q="unterminated SECRET123`} {
		_, err := Parse(strings.NewReader("OK=1\n" + in + "\n"))
		if err == nil || !strings.Contains(err.Error(), "line 2") {
			t.Errorf("%q: err = %v", in, err)
		} else if strings.Contains(err.Error(), "SECRET123") {
			t.Errorf("the error leaks the content: %v", err)
		}
	}
}

func TestLoadDoesNotOverrideTheEnvironment(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte("ENVFILE_TEST_A=from-file\nENVFILE_TEST_B=from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ENVFILE_TEST_A", "from-env")
	t.Setenv("ENVFILE_TEST_B", "") // so that it is restored afterwards
	os.Unsetenv("ENVFILE_TEST_B")

	if err := Load(path); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("ENVFILE_TEST_A"); got != "from-env" {
		t.Errorf("A = %q: the real environment must win", got)
	}
	if got := os.Getenv("ENVFILE_TEST_B"); got != "from-file" {
		t.Errorf("B = %q", got)
	}
}

func TestLoadMissingFile(t *testing.T) {
	if err := Load(filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Fatal("expected an error")
	}
}
