package main

import (
	"strings"
	"testing"
)

// A zero or negative --timeout would cancel the run before it starts.
func TestBackupRefusesANonPositiveTimeout(t *testing.T) {
	t.Setenv("ULTRON_HOME", t.TempDir())
	for _, v := range []string{"0s", "-1m"} {
		err := backupCmd([]string{"run", "--timeout", v})
		if err == nil || !strings.Contains(err.Error(), "--timeout must be positive") {
			t.Errorf("--timeout %s: err %v", v, err)
		}
	}
}
