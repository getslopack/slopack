package platform

import (
	"fmt"
	"io/fs"
	"os"
	"syscall"
	"unsafe"
)

// advapi32.dll and kernel32.dll are known DLLs, always loaded from the
// system directory.
var (
	advapi32                  = syscall.NewLazyDLL("advapi32.dll")
	convertStringSDToSD       = advapi32.NewProc("ConvertStringSecurityDescriptorToSecurityDescriptorW")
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
	accessAllowedACE         = 0
	accessDeniedACE          = 1
	systemSID                = "S-1-5-18"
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

// IsPrivate reports whether only the current user and the system can access
// path: its access control list allows no one else.
func IsPrivate(path string) (bool, error) {
	others, err := othersWithAccess(path)
	return len(others) == 0, err
}

// othersWithAccess lists who besides the current user and the system may
// access path, by the entries of its access control list.
func othersWithAccess(path string) ([]string, error) {
	user, err := currentUser()
	if err != nil {
		return nil, err
	}
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	var dacl unsafe.Pointer
	var sd uintptr
	if r, _, _ := getNamedSecurityInfo.Call(uintptr(unsafe.Pointer(name)), seFileObject, daclSecurityInformation,
		0, 0, uintptr(unsafe.Pointer(&dacl)), 0, uintptr(unsafe.Pointer(&sd))); r != 0 {
		return nil, fmt.Errorf("read the access of %s: %w", path, syscall.Errno(r))
	}
	defer func() { _, _, _ = localFree.Call(sd) }()
	if dacl == nil {
		return []string{"everyone (no access control list)"}, nil
	}
	var others []string
	count := *(*uint16)(unsafe.Add(dacl, 4)) // ACL: revision, pad, size, count
	entry := unsafe.Add(dacl, 8)
	for range count {
		kind := *(*byte)(entry) // ACE header: type, flags, size
		size := *(*uint16)(unsafe.Add(entry, 2))
		switch kind {
		case accessDeniedACE:
		case accessAllowedACE:
			sid, err := (*syscall.SID)(unsafe.Add(entry, 8)).String() // after header and mask
			if err != nil {
				return nil, err
			}
			if sid != user && sid != systemSID {
				others = append(others, sid)
			}
		default:
			others = append(others, fmt.Sprintf("an entry of type %d", kind))
		}
		entry = unsafe.Add(entry, size)
	}
	return others, nil
}

// captureMode is the permission bits WriteTree records for a file. Windows
// keeps no such bits, so they are derived: 0644 for a file and 0755 for a
// directory, without group and other bits if only the user can access it,
// and without write bits if it is read-only. It sets no executable bits. A
// private entry is recorded as one only the user can access.
func captureMode(path string, info fs.FileInfo, private bool) (fs.FileMode, error) {
	mode := fs.FileMode(0o644)
	if info.IsDir() {
		mode = 0o755
	}
	if info.Mode().Perm()&0o200 == 0 {
		mode &^= 0o222
	}
	if !private {
		var err error
		if private, err = IsPrivate(path); err != nil {
			return 0, err
		}
	}
	if private {
		mode &^= 0o077
	}
	return mode, nil
}
