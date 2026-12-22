package main

// The sign-in page looks like the Windows lock screen of this PC.

import (
	"bytes"
	"encoding/base64"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const logonUI = `SOFTWARE\Microsoft\Windows\CurrentVersion\Authentication\LogonUI`

func regString(root registry.Key, path, name string) string {
	k, err := registry.OpenKey(root, path, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer k.Close()
	v, _, _ := k.GetStringValue(name)
	return v
}

// shownUser is the person on the screen, or the last one if nobody is signed in.
func shownUser() string {
	if sid := consoleUser(); sid != nil {
		return sid.String()
	}
	return regString(registry.LOCAL_MACHINE, logonUI, "LastLoggedOnUserSID")
}

// lockPictures lists the places Windows keeps the lock screen picture, best first.
func lockPictures(sid string) []string {
	out := []string{regString(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows\CurrentVersion\PersonalizationCSP`, "LockScreenImagePath")}
	if sid != "" {
		app := regString(registry.USERS, sid+`\SOFTWARE\Microsoft\Windows\CurrentVersion\Lock Screen`, "LockAppAumId")
		if !strings.HasSuffix(app, "!WindowsDefaultLockScreen") { // Windows Spotlight
			creative := logonUI + `\Creative\` + sid
			if k, err := registry.OpenKey(registry.LOCAL_MACHINE, creative, registry.ENUMERATE_SUB_KEYS); err == nil {
				names, _ := k.ReadSubKeyNames(-1)
				k.Close()
				slices.Sort(names)
				slices.Reverse(names)
				for _, n := range names {
					out = append(out, regString(registry.LOCAL_MACHINE, creative+`\`+n, "landscapeImage"))
				}
			}
		}
		files, _ := filepath.Glob(filepath.Join(os.Getenv("ProgramData"), `Microsoft\Windows\SystemData`, sid, `ReadOnly\LockScreen_*\*_notdimmed.jpg`))
		stat := func(p string) (t time.Time, size int64) {
			if st, err := os.Stat(p); err == nil {
				t, size = st.ModTime().Truncate(time.Minute), st.Size() // sizes of one picture are written together
			}
			return
		}
		slices.SortFunc(files, func(a, b string) int {
			ta, sa := stat(a)
			tb, sb := stat(b)
			if c := tb.Compare(ta); c != 0 {
				return c
			}
			return int(sb - sa)
		})
		out = append(out, files...)
	}
	return append(out, filepath.Join(os.Getenv("SystemRoot"), `Web\Screen\img100.jpg`))
}

// readPicture returns a file only if it really is a picture.
func readPicture(path string, limit int64) (data []byte, kind string, mod time.Time) {
	if path == "" {
		return
	}
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > limit {
		return
	}
	b, err := io.ReadAll(io.LimitReader(f, limit))
	if k := http.DetectContentType(b); err == nil && strings.HasPrefix(k, "image/") {
		return b, k, st.ModTime()
	}
	return
}

func serveLockScreen(w http.ResponseWriter, r *http.Request) {
	for _, p := range lockPictures(shownUser()) {
		if b, kind, mod := readPicture(p, 32<<20); b != nil {
			w.Header().Set("Content-Type", kind)
			w.Header().Set("Cache-Control", "private, no-cache") // keep it, but ask whether it changed
			http.ServeContent(w, r, "", mod, bytes.NewReader(b))
			return
		}
	}
	http.NotFound(w, r)
}

type person struct {
	Account string `json:"account"`
	Name    string `json:"name"`
	Picture string `json:"picture"` // data URL, or empty
	Method  string `json:"method"`  // how this browser signed in
}

// whoami describes the person on the screen. Only for signed-in browsers: the
// page remembers it, so other visitors never learn the account name.
func (s *server) whoami(w http.ResponseWriter, r *http.Request) {
	method := s.authed(r)
	if method == "" {
		http.Error(w, "sign in first", http.StatusUnauthorized)
		return
	}
	me := person{Method: method}
	id := shownUser()
	if sid, err := windows.StringToSid(id); err == nil {
		me.Account, _, _, _ = sid.LookupAccount("")
		me.Name = me.Account
		if regString(registry.LOCAL_MACHINE, logonUI, "LastLoggedOnUserSID") == id {
			if n := regString(registry.LOCAL_MACHINE, logonUI, "LastLoggedOnDisplayName"); n != "" {
				me.Name = n
			}
		}
		pictures := `SOFTWARE\Microsoft\Windows\CurrentVersion\AccountPicture\Users\` + id
		for _, size := range []string{"Image448", "Image240", "Image192"} {
			if b, kind, _ := readPicture(regString(registry.LOCAL_MACHINE, pictures, size), 1<<20); b != nil {
				me.Picture = "data:" + kind + ";base64," + base64.StdEncoding.EncodeToString(b)
				break
			}
		}
	}
	writeJSON(w, me)
}
