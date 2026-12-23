//go:build darwin

package shipper

import "syscall"

const evtOnly = syscall.O_EVTONLY
