// WinBeam streams this PC's screen to a web browser on another device in the
// same home network, with mouse, keyboard, sound and clipboard.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"

	"golang.org/x/sys/windows/svc"
)

const appName = "WinBeam"

// userError is an error people can act on. The code is translated by the web
// page and the settings window (see locales/), the text is for logs and the CLI.
type userError struct{ code, text string }

func (e *userError) Error() string { return e.text }

func itoa(n int) string { return strconv.Itoa(n) }

func dataDir() string { return filepath.Join(os.Getenv("ProgramData"), appName) }

const usage = `Usage (in an administrator terminal):
  winbeamctl install             install or update the service; prints a new password on first install
  winbeamctl start | stop        start or stop the service
  winbeamctl status              show the current state as JSON
  winbeamctl set                 change settings; reads JSON from standard input
  winbeamctl add-network         trust the current network as a home network
  winbeamctl uninstall           remove the service, firewall rules, settings and files
`

func main() {
	if ok, _ := svc.IsWindowsService(); ok {
		openLog(dataDir(), "service.log")
		if err := svc.Run(appName, &service{}); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) < 2 {
		fmt.Print(usage)
		return
	}
	var err error
	switch os.Args[1] {
	case "agent": // started by the service
		fl := flag.NewFlagSet("agent", flag.ExitOnError)
		dir := fl.String("data", dataDir(), "data directory")
		exe, _ := os.Executable()
		ff := fl.String("ffmpeg", ffmpegPath(exe), "path to ffmpeg")
		fl.Parse(os.Args[2:])
		openLog(*dir, "agent.log")
		err = runAgent(*dir, *ff)
		log.Printf("agent exiting: %v", err)
	case "install":
		err = install()
	case "uninstall":
		err = uninstall()
	case "start":
		err = startService()
	case "stop":
		err = stopServiceCmd()
	case "status":
		err = printStatus()
	case "set":
		err = applyChange()
	case "check-login":
		err = checkLogin()
	case "add-network":
		err = changeConfig(addHome)
	default:
		fmt.Print(usage)
		os.Exit(2)
	}
	if err != nil {
		var ue *userError
		if errors.As(err, &ue) {
			fmt.Fprintf(os.Stderr, "error[%s]: %v\n", ue.code, err)
		} else {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
		}
		os.Exit(1)
	}
}

func openLog(dir, name string) {
	p := filepath.Join(dir, name)
	if st, err := os.Stat(p); err == nil && st.Size() > 2<<20 {
		os.Rename(p, p+".old")
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	log.SetOutput(io.MultiWriter(f, os.Stderr))
}
