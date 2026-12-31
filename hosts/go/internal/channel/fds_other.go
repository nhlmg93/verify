//go:build !linux && !darwin && !freebsd && !netbsd && !openbsd && !dragonfly

package channel

import "errors"

func openFDs(_, _ int) (*Conn, error) {
	return nil, errors.New("TEAR_CHANNEL_FDS is unsupported on this platform; use TEAR_CHANNEL_ADDR")
}
