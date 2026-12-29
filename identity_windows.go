package main

import (
	"fmt"
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const windowsACL = true

// os.Mkdir's permission bits do not restrict Windows ACLs. Create the
// directory with a protected DACL inherited only by its own children.
func mkdirPrivate(dir string) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return err
	}
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	return windows.CreateDirectory(p, &sa)
}

func singleLink(f *os.File, _ os.FileInfo) bool {
	var h syscall.ByHandleFileInformation
	return syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &h) == nil && h.NumberOfLinks == 1
}

func identity(f *os.File, _ os.FileInfo) (string, error) {
	var h syscall.ByHandleFileInformation
	err := syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &h)
	return fmt.Sprintf("%x-%x-%x-%x", h.VolumeSerialNumber, h.FileIndexHigh, h.FileIndexLow, h.CreationTime.Nanoseconds()), err
}
