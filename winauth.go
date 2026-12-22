package main

// Signing in with a Windows account. Windows checks the password; it is never stored.

import (
	"log"
	"os"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var pLogonUser = windows.NewLazySystemDLL("advapi32.dll").NewProc("LogonUserW")

var (
	errBadLogin  = &userError{"bad_login", "wrong user name or password"}
	errNoAccess  = &userError{"no_access", "this account is neither an administrator nor signed in on the PC"}
	errNoPass    = &userError{"no_password", "accounts without a password cannot sign in remotely"}
	errPassStale = &userError{"password_expired", "the Windows password has expired or must be changed"}
	errMethodOff = &userError{"method_off", "this sign-in method is switched off"}
	errLocked    = &userError{"account_locked", "Windows has locked this account"}
)

// localName accepts "anna", ".\anna" and "PC\anna".
func localName(login, host string) (string, bool) {
	if i := strings.IndexByte(login, '\\'); i >= 0 {
		if d := login[:i]; d != "." && !strings.EqualFold(d, host) {
			return "", false
		}
		login = login[i+1:]
	}
	return login, login != "" && !strings.ContainsAny(login, "\\\x00")
}

func windowsLogin(login, pass string) error {
	if pass == "" {
		return errNoPass
	}
	host, _ := os.Hostname()
	name, ok := localName(login, host)
	if !ok || strings.ContainsRune(pass, 0) {
		return errBadLogin
	}
	u, _ := windows.UTF16PtrFromString(name)
	d, _ := windows.UTF16PtrFromString(".")
	p, _ := windows.UTF16PtrFromString(pass)
	var tok windows.Token
	const network, defaultProvider = 3, 0
	r, _, e := pLogonUser.Call(uintptr(unsafe.Pointer(u)), uintptr(unsafe.Pointer(d)), uintptr(unsafe.Pointer(p)),
		network, defaultProvider, uintptr(unsafe.Pointer(&tok)))
	if r == 0 {
		log.Printf("Windows refused the sign-in: %v", e)
		switch e {
		case windows.ERROR_ACCOUNT_RESTRICTION:
			return errNoPass
		case windows.ERROR_PASSWORD_EXPIRED, windows.ERROR_PASSWORD_MUST_CHANGE:
			return errPassStale
		case windows.ERROR_ACCOUNT_LOCKED_OUT:
			return errLocked
		}
		return errBadLogin
	}
	defer tok.Close()
	tu, err := tok.GetTokenUser()
	if err != nil {
		return err
	}
	tg, err := tok.GetTokenGroups()
	if err != nil {
		return err
	}
	if !mayControl(tu.User.Sid, tg.AllGroups(), consoleUser()) {
		return errNoAccess
	}
	return nil
}

// mayControl: an administrator, or the person whose session is on the screen.
// Other accounts must not take over someone else's session.
func mayControl(user *windows.SID, groups []windows.SIDAndAttributes, console *windows.SID) bool {
	if console != nil && user.Equals(console) {
		return true
	}
	for _, g := range groups {
		if g.Sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) {
			return true
		}
	}
	return false
}

func consoleUser() *windows.SID {
	var t windows.Token
	if windows.WTSQueryUserToken(windows.WTSGetActiveConsoleSessionId(), &t) != nil {
		return nil // nobody is signed in
	}
	defer t.Close()
	u, err := t.GetTokenUser()
	if err != nil {
		return nil
	}
	s, _ := u.User.Sid.Copy()
	return s
}
