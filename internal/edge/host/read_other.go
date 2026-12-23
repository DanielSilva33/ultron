//go:build !darwin

package host

import (
	"context"
	"errors"
	"runtime"
)

func Read(context.Context, string) Sample {
	err := errors.New("read on macOS only")
	return Sample{Cores: runtime.NumCPU(), Errs: map[string]error{Pressure: err, Swap: err, Load: err, Heat: err, Disk: err}}
}
