package artifact

import (
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Inspect the open handle. FileMode permission bits don't describe Windows ACLs.
func Restricted(f *os.File, info os.FileInfo) bool {
	if !info.IsDir() {
		var attrs windows.ByHandleFileInformation
		if !info.Mode().IsRegular() || windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &attrs) != nil || attrs.NumberOfLinks != 1 {
			return false
		}
	}
	sd, err := windows.GetSecurityInfo(windows.Handle(f.Fd()), windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return false
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return false
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil || !owner.Equals(user.User.Sid) {
		return false
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		return false
	}
	for i := uint32(0); i < uint32(acl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(acl, i, &ace) != nil {
			return false
		}
		switch ace.Header.AceType {
		case windows.ACCESS_DENIED_ACE_TYPE:
			continue
		case windows.ACCESS_ALLOWED_ACE_TYPE:
			sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
			if !sid.Equals(owner) && !sid.IsWellKnown(windows.WinLocalSystemSid) && !sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// Windows does not support fsync on directory handles. Keep the file
// flush and atomic rename, without claiming power-loss durability.
func SyncDirectory(root *os.Root) error { return nil }
