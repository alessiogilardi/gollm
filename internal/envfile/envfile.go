// Package envfile reads KEY=value files, the usual ".env" format.
package envfile

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
)

var validKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Load sets the variables of the file that are not already in the environment.
// The real environment wins, so a file can hold defaults and a service manager
// or a shell can override them.
func Load(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	vars, err := Parse(f)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	for k, v := range vars {
		if _, set := os.LookupEnv(k); !set {
			if err := os.Setenv(k, v); err != nil {
				return err
			}
		}
	}
	return nil
}

// Parse reads the file format: one KEY=value per line, blank lines and lines
// starting with # are ignored, "export " is optional, and a value can be in
// single or double quotes (no escapes, no $expansion). Outside quotes, " #"
// starts a comment.
//
// Errors name the line, never its content, which can be a secret.
func Parse(r io.Reader) (map[string]string, error) {
	vars := map[string]string{}
	scanner := bufio.NewScanner(r)
	for n := 1; scanner.Scan(); n++ {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
		key, value, found := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if !found || !validKey.MatchString(key) {
			return nil, fmt.Errorf("line %d: expected KEY=value", n)
		}
		value, ok := unquote(strings.TrimSpace(value))
		if !ok {
			return nil, fmt.Errorf("line %d: unterminated quote", n)
		}
		vars[key] = value
	}
	return vars, scanner.Err()
}

func unquote(v string) (string, bool) {
	if v != "" && (v[0] == '"' || v[0] == '\'') {
		end := strings.IndexByte(v[1:], v[0])
		if end < 0 {
			return "", false
		}
		return v[1 : 1+end], true
	}
	if i := strings.Index(v, " #"); i >= 0 {
		v = strings.TrimSpace(v[:i])
	}
	return v, true
}
