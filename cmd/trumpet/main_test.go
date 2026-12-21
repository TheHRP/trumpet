package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRunPrintsUsage(t *testing.T) {
	var stderr bytes.Buffer
	if code := run([]string{"follow"}, &stderr); code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	for _, want := range []string{"usage: trumpet", `"follow" is not implemented yet`} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr lacks %q:\n%s", want, stderr.String())
		}
	}
}
