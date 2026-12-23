//go:build !darwin

package fence

import (
	"context"
	"errors"
	"os/exec"
)

// Command refuses: the fence is Seatbelt, and no other wall stands in.
func (s Spec) Command(context.Context, string, ...string) (*exec.Cmd, error) {
	return nil, errors.New("fence: only macOS has this fence (sandbox-exec); nothing runs unfenced")
}
