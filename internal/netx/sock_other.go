//go:build !linux

package netx

import "errors"

func setMark(fd, mark int) error { return errors.New("SO_MARK needs Linux") }

func bindDevice(fd int, dev string) error { return errors.New("SO_BINDTODEVICE needs Linux") }
