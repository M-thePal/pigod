package netx

import "syscall"

func setMark(fd, mark int) error {
	return syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_MARK, mark)
}

func bindDevice(fd int, dev string) error {
	return syscall.BindToDevice(fd, dev)
}
