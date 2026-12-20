package config

import "testing"

func TestExampleConfigIsValid(t *testing.T) {
	if _, err := Load("../../examples/gollmd.yaml"); err != nil {
		t.Fatal(err)
	}
}
