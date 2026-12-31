package config_test

import (
	"path/filepath"
	"testing"

	"github.com/whynpc9/dbark/internal/config"
	"golang.org/x/sys/windows"
)

func TestCredentialACL(t *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sid := user.User.Sid
	cred := config.Credential{File: write(t, filepath.Join(t.TempDir(), "secret"), "synthetic")}
	setACL := func(extra string) {
		t.Helper()
		sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + sid.String() + ")" + extra)
		if err != nil {
			t.Fatal(err)
		}
		acl, _, err := sd.DACL()
		if err != nil {
			t.Fatal(err)
		}
		err = windows.SetNamedSecurityInfo(cred.File, windows.SE_FILE_OBJECT,
			windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
			sid, nil, acl, nil)
		if err != nil {
			t.Fatal(err)
		}
	}
	setACL("")
	if got, err := cred.Resolve(); err != nil || got != "synthetic" {
		t.Fatal("owner-only credential rejected")
	}
	setACL("(A;;FR;;;WD)")
	if _, err := cred.Resolve(); err == nil {
		t.Fatal("accepted credential readable by Everyone")
	}
}
