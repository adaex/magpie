package daemon

import (
	"errors"
	"fmt"
	"html"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/yetone/magpie/internal/lazyre"
)

// launchd runs the service as a launch agent of the user's: started at
// login, and again when it stops with a failure.
type launchd struct{}

// Label is the launch agent's; the tray's at login is com.yetone.magpie.
const Label = "com.yetone.magpie.serve"

// Timing and command hooks for launchd unload/bootstrap; vars so tests drive
// them deterministically without waiting on the real clock or calling the
// system's launchctl.
var (
	// unloadTimeout bounds how long unload waits for launchd to drop the
	// service after bootout: well past magpie serve's default 7s drain and
	// launchd's 20s ExitTimeOut, and stretched when MAGPIE_DRAIN asks more.
	unloadTimeout    = 30 * time.Second
	unloadMaxTimeout = 5 * time.Minute
	unloadPollInit   = 50 * time.Millisecond
	unloadPollMax    = 200 * time.Millisecond

	// bootstrapAttempts and bootstrapBackoff cover the brief window after
	// `launchctl print` stops seeing the job where launchd can still fail
	// bootstrap with errno 5 (Input/output error) while clearing its slot.
	bootstrapAttempts = 5
	bootstrapBackoff  = 100 * time.Millisecond

	launchdNow   = time.Now
	launchdSleep = time.Sleep
	launchctl    = func(args ...string) (string, error) { return run("launchctl", args...) }
)

const unloadDrainHeadroom = 15 * time.Second

// drainPlistRe reads MAGPIE_DRAIN from a launch agent plist (compact or
// indented XML) so unload leaves room for a longer configured drain.
var drainPlistRe = lazyre.New(`<key>MAGPIE_DRAIN</key>\s*<string>([^<]*)</string>`)

func home() string {
	h, _ := os.UserHomeDir()
	return h
}

func (launchd) file() string {
	return filepath.Join(home(), "Library", "LaunchAgents", Label+".plist")
}

func logFile() string { return filepath.Join(home(), "Library", "Logs", "magpie", "serve.log") }

func (launchd) logs() string { return "tail -f " + strconv.Quote(logFile()) }

func domain() string  { return "gui/" + strconv.Itoa(os.Getuid()) }
func service() string { return domain() + "/" + Label }

// plist is the launch agent running exe with args, with env set in it.
// ProcessType is Standard, not Background: the gateway is on the request
// path of interactive agents, and Background throttles it on macOS.
func plist(exe string, args, env []string) string {
	s := func(v string) string { return "<string>" + html.EscapeString(v) + "</string>" }
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<!-- Written by magpie daemon install; magpie daemon uninstall removes it. -->
<plist version="1.0">
<dict>
	<key>Label</key>` + s(Label) + `
	<key>ProgramArguments</key>
	<array>` + s(exe) + strings.Join(mapped(args, s), "") + `</array>
	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key>
	<dict><key>SuccessfulExit</key><false/></dict>
	<key>ThrottleInterval</key><integer>5</integer>
	` + processType + `
	<key>StandardOutPath</key>` + s(logFile()) + `
	<key>StandardErrorPath</key>` + s(logFile()) + `
`)
	if len(env) > 0 {
		b.WriteString("\t<key>EnvironmentVariables</key>\n\t<dict>\n")
		for _, kv := range env {
			k, v, _ := strings.Cut(kv, "=")
			b.WriteString("\t\t<key>" + html.EscapeString(k) + "</key>" + s(v) + "\n")
		}
		b.WriteString("\t</dict>\n")
	}
	b.WriteString("</dict>\n</plist>\n")
	return b.String()
}

func (l launchd) install(exe string, args, env []string) error {
	if err := os.MkdirAll(filepath.Dir(l.file()), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(logFile()), 0o755); err != nil {
		return err
	}
	// Read any MAGPIE_DRAIN from the currently installed plist before
	// overwriting it, so unload waits long enough for the running job.
	prevWait := l.unloadWait()
	if err := private(l.file(), []byte(plist(exe, args, env))); err != nil {
		return err
	}
	// one loaded before runs the old plist until it is taken out
	if err := l.unloadFor(max(prevWait, l.unloadWait())); err != nil {
		return err
	}
	return l.bootstrap()
}

func (l launchd) uninstall() error {
	if _, err := os.Stat(l.file()); err != nil {
		return nil
	}
	if err := l.unload(); err != nil {
		return err
	}
	if err := os.Remove(l.file()); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// loaded reports whether launchd has the agent, running or not.
func (launchd) loaded() bool {
	_, err := launchctl("print", service())
	return err == nil
}

// unload takes the agent out of launchd, stopping it, and waits until
// launchd removes the job from its domain; one not loaded is no failure.
// `launchctl bootout` returns asynchronously while `magpie serve` drains on
// SIGTERM, so calling bootstrap or kickstart immediately hits errno 5
// ("Bootstrap failed: 5: Input/output error") or kickstarts the exiting job
// (#9233).
func (l launchd) unload() error {
	return l.unloadFor(l.unloadWait())
}

func (l launchd) unloadFor(wait time.Duration) error {
	if !l.loaded() {
		return nil
	}
	checked := false
	if _, err := launchctl("bootout", service()); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return err
		}
		if !l.loaded() {
			return nil
		}
		if !isBootoutInProgress(err) {
			return err
		}
		checked = true
	}
	deadline := launchdNow().Add(wait)
	step := unloadPollInit
	for {
		if !checked && !l.loaded() {
			return nil
		}
		checked = false
		now := launchdNow()
		if !now.Before(deadline) {
			return fmt.Errorf("launchd: %s did not unload within %s", service(), wait)
		}
		delay := deadline.Sub(now)
		if step > 0 && step < delay {
			delay = step
		}
		launchdSleep(delay)
		if step > 0 && step < unloadPollMax {
			step = min(step*2, unloadPollMax)
		}
	}
}

// unloadWait returns how long unload waits for the job to leave launchd: at
// least unloadTimeout, extended (up to unloadMaxTimeout) when MAGPIE_DRAIN
// in the current environment or the installed plist requests a longer drain.
func (l launchd) unloadWait() time.Duration {
	wait := unloadTimeout
	drain := parseDrain(os.Getenv("MAGPIE_DRAIN"))
	if b, err := os.ReadFile(l.file()); err == nil {
		if m := drainPlistRe.FindStringSubmatch(string(b)); m != nil {
			drain = max(drain, parseDrain(html.UnescapeString(m[1])))
		}
	}
	if drain > 0 {
		need := min(drain+unloadDrainHeadroom, unloadMaxTimeout)
		wait = max(wait, need)
	}
	return wait
}

// parseDrain parses MAGPIE_DRAIN (positive integer seconds or Go duration,
// matching cli's drainGrace), capped at unloadMaxTimeout without overflow.
func parseDrain(v string) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		if n <= 0 {
			return 0
		}
		if n > int64(unloadMaxTimeout/time.Second) {
			return unloadMaxTimeout
		}
		return time.Duration(n) * time.Second
	}
	if d, err := time.ParseDuration(v); err == nil && d > 0 {
		return min(d, unloadMaxTimeout)
	}
	return 0
}

// isBootoutInProgress reports launchd's errno 36 (EINPROGRESS) when bootout
// is already tearing the job down.
func isBootoutInProgress(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "Operation now in progress") ||
		strings.Contains(msg, "Boot-out failed: 36:")
}

// isBootstrapTransientEIO reports launchd's transient errno 5 (EIO) while a
// job's domain record is still being cleared right after bootout.
func isBootstrapTransientEIO(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "Bootstrap failed: 5:") ||
		strings.Contains(msg, "Input/output error")
}

// bootstrap loads the launch agent into the user's gui domain, retrying
// only launchd's transient EIO 5 window with short exponential backoff.
func (l launchd) bootstrap() error {
	attempts := max(1, bootstrapAttempts)
	delay := bootstrapBackoff
	var err error
	for i := range attempts {
		_, err = launchctl("bootstrap", domain(), l.file())
		if err == nil || !isBootstrapTransientEIO(err) || i == attempts-1 {
			return err
		}
		launchdSleep(delay)
		delay *= 2
	}
	return err
}

func (l launchd) start() error {
	if l.mended() {
		if err := l.unload(); err != nil {
			return err
		}
		return l.bootstrap()
	}
	if !l.loaded() {
		return l.bootstrap()
	}
	_, err := launchctl("kickstart", service())
	return err
}

// stop takes it out of launchd: stopped alone, KeepAlive would have it
// back. The next login, or start, loads it again.
func (l launchd) stop() error {
	return l.unload()
}

// restart takes the agent out and loads it again: launchd reads the file
// when it loads it, not on a kickstart, so a file mended or changed since
// (Mend, as the service started) is what runs.
func (l launchd) restart() error {
	if err := l.unload(); err != nil {
		return err
	}
	l.mended()
	return l.bootstrap()
}

// oldProcessType is what an agent written before #2961 runs the gateway
// as, and processType what plist writes now.
const (
	oldProcessType = "<key>ProcessType</key><string>Background</string>"
	processType    = "<key>ProcessType</key><string>Standard</string>"
)

// mended rewrites an agent written before #2961, which ran the gateway as
// Background, to run it as Standard, and says whether it did. It changes
// that line alone: the rest is the user's install. launchd takes it up
// when it next loads the agent: at the next login, or a start or restart.
func (l launchd) mended() bool {
	b, err := os.ReadFile(l.file())
	if err != nil || !strings.Contains(string(b), oldProcessType) {
		return false
	}
	if err := private(l.file(), []byte(strings.Replace(string(b), oldProcessType, processType, 1))); err != nil {
		log.Printf("daemon: can't rewrite %s to run the gateway as Standard: %v", l.file(), err)
		return false
	}
	return true
}

func (l launchd) status() (Status, error) {
	// a plist in LaunchAgents is loaded at every login
	st := Status{Enabled: true}
	out, err := launchctl("print", service())
	if err != nil {
		st.State = "not loaded"
		return st, nil
	}
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), " = ")
		if !ok {
			continue
		}
		switch k {
		case "state":
			if st.State == "" {
				st.State = v
			}
		case "pid":
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				st.PID = n
			}
		case "last exit code":
			if v != "0" && !strings.HasPrefix(v, "(never") {
				st.LastExit = v
			}
		}
	}
	st.Running = st.State == "running"
	return st, nil
}

func mapped(xs []string, f func(string) string) []string {
	out := make([]string, len(xs))
	for i, x := range xs {
		out[i] = f(x)
	}
	return out
}
