package platform

import (
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"syscall"
	"unsafe"
)

// advapi32.dll and kernel32.dll are known DLLs, always loaded from the
// system directory.
var (
	advapi32                  = syscall.NewLazyDLL("advapi32.dll")
	convertStringSDToSD       = advapi32.NewProc("ConvertStringSecurityDescriptorToSecurityDescriptorW")
	convertSDToStringSD       = advapi32.NewProc("ConvertSecurityDescriptorToStringSecurityDescriptorW")
	getSecurityDescriptorDACL = advapi32.NewProc("GetSecurityDescriptorDacl")
	setNamedSecurityInfo      = advapi32.NewProc("SetNamedSecurityInfoW")
	getNamedSecurityInfo      = advapi32.NewProc("GetNamedSecurityInfoW")
	localFree                 = syscall.NewLazyDLL("kernel32.dll").NewProc("LocalFree")
)

const (
	seFileObject             = 1
	daclSecurityInformation  = 0x4
	protectedDACLInformation = 0x80000000
	sddlRevision             = 1
)

func currentUser() (string, error) {
	tok, err := syscall.OpenCurrentProcessToken()
	if err != nil {
		return "", err
	}
	defer func() { _ = tok.Close() }()
	u, err := tok.GetTokenUser()
	if err != nil {
		return "", err
	}
	return u.User.Sid.String()
}

// MakePrivate replaces the access control list of path with one that grants
// access only to the current user and the system, and is not inherited from
// the parent. Files created later in a private directory inherit it.
func MakePrivate(path string) error {
	user, err := currentUser()
	if err != nil {
		return err
	}
	inherit := ""
	if info, err := os.Stat(path); err != nil {
		return err
	} else if info.IsDir() {
		inherit = "OICI"
	}
	sddl, err := syscall.UTF16PtrFromString(fmt.Sprintf("D:P(A;%[1]s;FA;;;%[2]s)(A;%[1]s;FA;;;SY)", inherit, user))
	if err != nil {
		return err
	}
	var sd uintptr
	if r, _, err := convertStringSDToSD.Call(uintptr(unsafe.Pointer(sddl)), sddlRevision, uintptr(unsafe.Pointer(&sd)), 0); r == 0 {
		return fmt.Errorf("make %s private: %w", path, err)
	}
	defer func() { _, _, _ = localFree.Call(sd) }()
	var present, defaulted int32
	var dacl uintptr
	if r, _, err := getSecurityDescriptorDACL.Call(sd, uintptr(unsafe.Pointer(&present)), uintptr(unsafe.Pointer(&dacl)), uintptr(unsafe.Pointer(&defaulted))); r == 0 {
		return fmt.Errorf("make %s private: %w", path, err)
	}
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	if r, _, _ := setNamedSecurityInfo.Call(uintptr(unsafe.Pointer(name)), seFileObject,
		daclSecurityInformation|protectedDACLInformation, 0, 0, dacl, 0); r != 0 {
		return fmt.Errorf("make %s private: %w", path, syscall.Errno(r))
	}
	return nil
}

// ace matches an access control entry in SDDL: type and trustee.
var ace = regexp.MustCompile(`\(([A-Z]+);[^;]*;[^;]*;[^;]*;[^;]*;([^;)]*)\)`)

// IsPrivate reports whether only the current user and the system can access
// path: its access control list allows no one else.
func IsPrivate(path string) (bool, error) {
	user, err := currentUser()
	if err != nil {
		return false, err
	}
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return false, err
	}
	var dacl, sd uintptr
	if r, _, _ := getNamedSecurityInfo.Call(uintptr(unsafe.Pointer(name)), seFileObject, daclSecurityInformation,
		0, 0, uintptr(unsafe.Pointer(&dacl)), 0, uintptr(unsafe.Pointer(&sd))); r != 0 {
		return false, fmt.Errorf("read the access of %s: %w", path, syscall.Errno(r))
	}
	defer func() { _, _, _ = localFree.Call(sd) }()
	if dacl == 0 {
		return false, nil // no list: everyone has access
	}
	var str *uint16
	if r, _, err := convertSDToStringSD.Call(sd, sddlRevision, daclSecurityInformation, uintptr(unsafe.Pointer(&str)), 0); r == 0 {
		return false, fmt.Errorf("read the access of %s: %w", path, err)
	}
	defer func() { _, _, _ = localFree.Call(uintptr(unsafe.Pointer(str))) }()
	for _, m := range ace.FindAllStringSubmatch(utf16String(str), -1) {
		if m[1] == "A" && m[2] != user && m[2] != "SY" {
			return false, nil
		}
		if m[1] != "A" && m[1] != "D" {
			return false, nil // object or callback entries: not understood here
		}
	}
	return true, nil
}

// utf16String converts a NUL-terminated string from the Windows API.
func utf16String(p *uint16) string {
	n := 0
	for ptr := unsafe.Pointer(p); *(*uint16)(ptr) != 0; ptr = unsafe.Add(ptr, 2) {
		n++
	}
	return syscall.UTF16ToString(unsafe.Slice(p, n))
}

// captureMode is the permission bits WriteTree records for a file. Windows
// keeps no such bits, so they are derived: 0644 for a file and 0755 for a
// directory, without group and other bits if only the user can access it,
// and without write bits if it is read-only. Executable bits are lost.
func captureMode(path string, info fs.FileInfo) (fs.FileMode, error) {
	mode := fs.FileMode(0o644)
	if info.IsDir() {
		mode = 0o755
	}
	if info.Mode().Perm()&0o200 == 0 {
		mode &^= 0o222
	}
	private, err := IsPrivate(path)
	if err != nil {
		return 0, err
	}
	if private {
		mode &^= 0o077
	}
	return mode, nil
}
