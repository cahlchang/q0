package main

import (
	"fmt"
	"os"
	"syscall"
)

func identity(f *os.File, _ os.FileInfo) (string, error) {
	var h syscall.ByHandleFileInformation
	err := syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &h)
	return fmt.Sprintf("%x-%x-%x-%x", h.VolumeSerialNumber, h.FileIndexHigh, h.FileIndexLow, h.CreationTime.Nanoseconds()), err
}
