package daemon

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/testenv"
)

// launchdHarness isolates HOME, forces goos="darwin", replaces launchctl with
// an in-memory stub and drives launchdNow/launchdSleep on a fake clock so
// tests run deterministically in <1ms on macOS, Linux and Windows.
type launchdHarness struct {
	t      *testing.T
	dir    string
	now    time.Time
	sleeps []time.Duration
	calls  []string
}

func newLaunchdHarness(t *testing.T, fn func(args ...string) (string, error)) *launchdHarness {
	t.Helper()
	prevGoos, prevSelf, prevAuto, prevWiden := goos, self, autostartEnabled, widenPath
	prevLaunchctl, prevNow, prevSleep := launchctl, launchdNow, launchdSleep
	prevTimeout, prevMax := unloadTimeout, unloadMaxTimeout
	prevPollInit, prevPollMax := unloadPollInit, unloadPollMax
	prevAttempts, prevBackoff := bootstrapAttempts, bootstrapBackoff
	t.Cleanup(func() {
		goos, self, autostartEnabled, widenPath = prevGoos, prevSelf, prevAuto, prevWiden
		launchctl, launchdNow, launchdSleep = prevLaunchctl, prevNow, prevSleep
		unloadTimeout, unloadMaxTimeout = prevTimeout, prevMax
		unloadPollInit, unloadPollMax = prevPollInit, prevPollMax
		bootstrapAttempts, bootstrapBackoff = prevAttempts, prevBackoff
	})

	h := &launchdHarness{
		t:   t,
		dir: t.TempDir(),
		now: time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC),
	}
	goos = "darwin"
	widenPath = func() {}
	self = func() (string, error) { return "/opt/magpie/magpie", nil }
	autostartEnabled = func() bool { return false }
	testenv.SetHome(t, filepath.Join(h.dir, "home"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(h.dir, "home", ".config"))
	t.Setenv("MAGPIE_DRAIN", "")

	launchdNow = func() time.Time { return h.now }
	launchdSleep = func(d time.Duration) {
		h.sleeps = append(h.sleeps, d)
		h.now = h.now.Add(d)
	}
	launchctl = func(args ...string) (string, error) {
		h.calls = append(h.calls, strings.Join(args, " "))
		return fn(args...)
	}
	return h
}

func (h *launchdHarness) elapsed() time.Duration {
	var total time.Duration
	for _, d := range h.sleeps {
		total += d
	}
	return total
}

func (h *launchdHarness) writePlist(content string) string {
	h.t.Helper()
	p := (launchd{}).file()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		h.t.Fatal(err)
	}
	return p
}

func (h *launchdHarness) standardPlist() string {
	return h.writePlist(plist("/opt/magpie/magpie", []string{"serve"}, nil))
}

func (h *launchdHarness) backgroundPlist() string {
	old := strings.Replace(plist("/opt/magpie/magpie", []string{"serve"}, nil), processType, oldProcessType, 1)
	return h.writePlist(old)
}

func errLaunchctl(args []string, detail string) error {
	return fmt.Errorf("launchctl %s: %s", strings.Join(args, " "), detail)
}

// Core race 1 (#9233): `launchctl bootout` returns 0 while `magpie serve` is
// still draining on SIGTERM, so `launchctl print` keeps reporting the job for
// several polls. Restart must wait until the job leaves launchd and then call
// bootstrap (never kickstart).
func TestLaunchdRestartWaitsForAsyncUnload(t *testing.T) {
	loaded := true
	bootedOut := false
	drainingPolls := 3
	var bootstrappedWhileLoaded bool

	h := newLaunchdHarness(t, func(args ...string) (string, error) {
		switch args[0] {
		case "print":
			if !loaded {
				return "Could not find service", errLaunchctl(args, "Could not find service")
			}
			if bootedOut {
				if drainingPolls > 0 {
					drainingPolls--
					return "state = SIGTERMed\npid = 4242\n", nil
				}
				loaded = false
				return "Could not find service", errLaunchctl(args, "Could not find service")
			}
			return "state = running\npid = 4242\n", nil
		case "bootout":
			bootedOut = true
			return "", nil
		case "bootstrap":
			if loaded {
				bootstrappedWhileLoaded = true
				return "", errLaunchctl(args, "Bootstrap failed: 5: Input/output error")
			}
			loaded = true
			bootedOut = false
			return "", nil
		case "kickstart":
			return "", nil
		default:
			t.Fatalf("unexpected launchctl %v", args)
			return "", nil
		}
	})
	h.standardPlist()

	if err := Restart(); err != nil {
		t.Fatalf("Restart() failed: %v\ncalls: %v", err, h.calls)
	}
	if bootstrappedWhileLoaded {
		t.Fatal("Restart() called bootstrap while the old job was still draining")
	}
	for _, c := range h.calls {
		if strings.HasPrefix(c, "kickstart ") {
			t.Fatalf("Restart() mistakenly called kickstart on the draining job:\n%s", strings.Join(h.calls, "\n"))
		}
	}
	last := h.calls[len(h.calls)-1]
	if !strings.HasPrefix(last, "bootstrap ") {
		t.Fatalf("last call = %q, want bootstrap; all calls:\n%s", last, strings.Join(h.calls, "\n"))
	}
	wantSleeps := []time.Duration{50 * time.Millisecond, 100 * time.Millisecond, 200 * time.Millisecond}
	if !slices.Equal(h.sleeps, wantSleeps) {
		t.Errorf("sleeps = %v, want %v", h.sleeps, wantSleeps)
	}
}

// Core race 2 (#9233): `magpie daemon install` over a running service writes
// the new plist, runs bootout, and must wait for the old job to finish
// draining before calling bootstrap so launchd does not reject it with EIO 5.
func TestLaunchdInstallWaitsForAsyncUnload(t *testing.T) {
	loaded := true
	bootedOut := false
	drainingPolls := 3

	h := newLaunchdHarness(t, func(args ...string) (string, error) {
		switch args[0] {
		case "print":
			if !loaded {
				return "Could not find service", errLaunchctl(args, "Could not find service")
			}
			if bootedOut {
				if drainingPolls > 0 {
					drainingPolls--
					return "state = SIGTERMed\n", nil
				}
				loaded = false
				return "Could not find service", errLaunchctl(args, "Could not find service")
			}
			return "state = running\n", nil
		case "bootout":
			bootedOut = true
			return "", nil
		case "bootstrap":
			if loaded {
				return "", errLaunchctl(args, "Bootstrap failed: 5: Input/output error\nTry re-running the command as root for richer errors.")
			}
			loaded = true
			bootedOut = false
			return "", nil
		default:
			t.Fatalf("unexpected launchctl %v", args)
			return "", nil
		}
	})

	if err := Install(Options{}); err != nil {
		t.Fatalf("Install() failed: %v\ncalls:\n%s", err, strings.Join(h.calls, "\n"))
	}
	if drainingPolls != 0 {
		t.Errorf("drainingPolls remaining = %d, want 0", drainingPolls)
	}
	if !strings.HasPrefix(h.calls[len(h.calls)-1], "bootstrap ") {
		t.Errorf("last call = %q, want bootstrap", h.calls[len(h.calls)-1])
	}
}

// Core race 3 (#9233): `start` mending a legacy Background plist to Standard
// must wait for bootout to finish draining and then bootstrap the mended plist
// instead of kickstarting the old job.
func TestLaunchdStartMendedWaitsForAsyncUnload(t *testing.T) {
	loaded := true
	bootedOut := false
	drainingPolls := 3

	h := newLaunchdHarness(t, func(args ...string) (string, error) {
		switch args[0] {
		case "print":
			if !loaded {
				return "Could not find service", errLaunchctl(args, "Could not find service")
			}
			if bootedOut {
				if drainingPolls > 0 {
					drainingPolls--
					return "state = SIGTERMed\n", nil
				}
				loaded = false
				return "Could not find service", errLaunchctl(args, "Could not find service")
			}
			return "state = running\n", nil
		case "bootout":
			bootedOut = true
			return "", nil
		case "bootstrap":
			if loaded {
				return "", errLaunchctl(args, "Bootstrap failed: 5: Input/output error")
			}
			loaded = true
			bootedOut = false
			return "", nil
		case "kickstart":
			return "", nil
		default:
			t.Fatalf("unexpected launchctl %v", args)
			return "", nil
		}
	})
	file := h.backgroundPlist()

	if err := Start(); err != nil {
		t.Fatalf("Start() failed: %v\ncalls:\n%s", err, strings.Join(h.calls, "\n"))
	}
	for _, c := range h.calls {
		if strings.HasPrefix(c, "kickstart ") {
			t.Fatalf("Start() after mend called kickstart:\n%s", strings.Join(h.calls, "\n"))
		}
	}
	if !strings.HasPrefix(h.calls[len(h.calls)-1], "bootstrap ") {
		t.Fatalf("last call = %q, want bootstrap", h.calls[len(h.calls)-1])
	}
	b, err := os.ReadFile(file)
	if err != nil || !strings.Contains(string(b), processType) || strings.Contains(string(b), oldProcessType) {
		t.Errorf("mended plist did not switch to Standard: %v\n%s", err, b)
	}

	// Normal Start() on an already-Standard loaded job still kickstarts.
	h.calls = nil
	if err := Start(); err != nil {
		t.Fatalf("second Start() failed: %v", err)
	}
	if len(h.calls) != 2 || !strings.HasPrefix(h.calls[0], "print ") || !strings.HasPrefix(h.calls[1], "kickstart ") {
		t.Errorf("loaded Standard Start() calls = %v, want [print, kickstart]", h.calls)
	}

	// Mended Start() when not currently loaded skips bootout and bootstraps.
	loaded = false
	h.backgroundPlist()
	h.calls = nil
	if err := Start(); err != nil {
		t.Fatalf("unloaded mended Start() failed: %v", err)
	}
	if len(h.calls) != 2 || !strings.HasPrefix(h.calls[0], "print ") || !strings.HasPrefix(h.calls[1], "bootstrap ") {
		t.Errorf("unloaded mended Start() calls = %v, want [print, bootstrap]", h.calls)
	}
}

// Core race 4 (#9233): `stop` and `uninstall` both wait until the job has
// completely left launchd; `uninstall` removes the plist only after unload
// completes.
func TestLaunchdStopAndUninstallWaitForAsyncUnload(t *testing.T) {
	t.Run("stop", func(t *testing.T) {
		loaded := true
		bootedOut := false
		drainingPolls := 3

		h := newLaunchdHarness(t, func(args ...string) (string, error) {
			switch args[0] {
			case "print":
				if !loaded {
					return "Could not find service", errLaunchctl(args, "Could not find service")
				}
				if bootedOut {
					if drainingPolls > 0 {
						drainingPolls--
						return "state = SIGTERMed\n", nil
					}
					loaded = false
					return "Could not find service", errLaunchctl(args, "Could not find service")
				}
				return "state = running\n", nil
			case "bootout":
				bootedOut = true
				return "", nil
			default:
				t.Fatalf("unexpected launchctl %v", args)
				return "", nil
			}
		})
		h.standardPlist()

		if err := Stop(); err != nil {
			t.Fatalf("Stop() failed: %v", err)
		}
		if loaded {
			t.Fatal("Stop() returned while the job was still loaded in launchd")
		}
		if len(h.sleeps) != 3 {
			t.Errorf("sleeps = %v, want 3 polls", h.sleeps)
		}

		// Calling Stop() when already unloaded is a no-op with no bootout.
		h.calls = nil
		if err := Stop(); err != nil {
			t.Fatalf("second Stop() failed: %v", err)
		}
		if len(h.calls) != 1 || !strings.HasPrefix(h.calls[0], "print ") {
			t.Errorf("already-stopped calls = %v, want single print", h.calls)
		}
	})

	t.Run("uninstall", func(t *testing.T) {
		loaded := true
		bootedOut := false
		drainingPolls := 3
		var file string
		plistGoneEarly := false

		h := newLaunchdHarness(t, func(args ...string) (string, error) {
			if _, err := os.Stat(file); err != nil {
				plistGoneEarly = true
			}
			switch args[0] {
			case "print":
				if !loaded {
					return "Could not find service", errLaunchctl(args, "Could not find service")
				}
				if bootedOut {
					if drainingPolls > 0 {
						drainingPolls--
						return "state = SIGTERMed\n", nil
					}
					loaded = false
					return "Could not find service", errLaunchctl(args, "Could not find service")
				}
				return "state = running\n", nil
			case "bootout":
				bootedOut = true
				return "", nil
			default:
				t.Fatalf("unexpected launchctl %v", args)
				return "", nil
			}
		})
		file = h.standardPlist()

		if err := Uninstall(); err != nil {
			t.Fatalf("Uninstall() failed: %v", err)
		}
		if loaded {
			t.Fatal("Uninstall() returned while the job was still loaded")
		}
		if plistGoneEarly {
			t.Fatal("Uninstall() deleted the plist before launchd finished unloading")
		}
		if _, err := os.Stat(file); !os.IsNotExist(err) {
			t.Errorf("plist still exists after Uninstall(): %v", err)
		}
	})
}

// Transient `Bootstrap failed: 5: Input/output error` right after unload is
// retried with short backoff; persistent EIO stops at the attempt cap; non-EIO
// errors fail immediately without retry.
func TestLaunchdBootstrapRetriesTransientEIOOnly(t *testing.T) {
	t.Run("transient_eio_recovers", func(t *testing.T) {
		bootstrapCalls := 0
		h := newLaunchdHarness(t, func(args ...string) (string, error) {
			switch args[0] {
			case "print":
				return "Could not find service", errLaunchctl(args, "Could not find service")
			case "bootstrap":
				bootstrapCalls++
				if bootstrapCalls <= 2 {
					return "", errLaunchctl(args, "Bootstrap failed: 5: Input/output error\nTry re-running the command as root for richer errors.")
				}
				return "", nil
			default:
				t.Fatalf("unexpected launchctl %v", args)
				return "", nil
			}
		})

		if err := Install(Options{}); err != nil {
			t.Fatalf("Install() failed on transient EIO: %v", err)
		}
		if bootstrapCalls != 3 {
			t.Errorf("bootstrap calls = %d, want 3", bootstrapCalls)
		}
		wantSleeps := []time.Duration{100 * time.Millisecond, 200 * time.Millisecond}
		if !slices.Equal(h.sleeps, wantSleeps) {
			t.Errorf("sleeps = %v, want %v", h.sleeps, wantSleeps)
		}

		// Start and Restart reuse the same bootstrap retry path.
		bootstrapCalls = 0
		h.sleeps = nil
		if err := Start(); err != nil {
			t.Fatalf("Start() failed on transient EIO: %v", err)
		}
		if bootstrapCalls != 3 {
			t.Errorf("Start() bootstrap calls = %d, want 3", bootstrapCalls)
		}

		bootstrapCalls = 0
		h.sleeps = nil
		if err := Restart(); err != nil {
			t.Fatalf("Restart() failed on transient EIO: %v", err)
		}
		if bootstrapCalls != 3 {
			t.Errorf("Restart() bootstrap calls = %d, want 3", bootstrapCalls)
		}
	})

	t.Run("persistent_eio_stops_at_limit", func(t *testing.T) {
		bootstrapCalls := 0
		h := newLaunchdHarness(t, func(args ...string) (string, error) {
			switch args[0] {
			case "print":
				return "Could not find service", errLaunchctl(args, "Could not find service")
			case "bootstrap":
				bootstrapCalls++
				return "", errLaunchctl(args, "Bootstrap failed: 5: Input/output error")
			default:
				t.Fatalf("unexpected launchctl %v", args)
				return "", nil
			}
		})

		err := Install(Options{})
		if err == nil || !strings.Contains(err.Error(), "Input/output error") {
			t.Fatalf("Install() err = %v, want Input/output error", err)
		}
		if bootstrapCalls != bootstrapAttempts {
			t.Errorf("bootstrap calls = %d, want %d", bootstrapCalls, bootstrapAttempts)
		}
		wantSleeps := []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond, 800 * time.Millisecond}
		if !slices.Equal(h.sleeps, wantSleeps) {
			t.Errorf("sleeps = %v, want %v", h.sleeps, wantSleeps)
		}
	})

	for _, c := range []struct {
		name string
		msg  string
	}{
		{"domain_error_125", "Bootstrap failed: 125: Domain does not support specified action"},
		{"errno_51_not_5", "Bootstrap failed: 51: Network is unreachable"},
		{"permission_denied", "Bootstrap failed: 1: Operation not permitted"},
		{"bad_plist", "Load failed: 122: Path had bad ownership/permissions"},
	} {
		t.Run("no_retry_"+c.name, func(t *testing.T) {
			bootstrapCalls := 0
			h := newLaunchdHarness(t, func(args ...string) (string, error) {
				switch args[0] {
				case "print":
					return "Could not find service", errLaunchctl(args, "Could not find service")
				case "bootstrap":
					bootstrapCalls++
					return "", errLaunchctl(args, c.msg)
				default:
					t.Fatalf("unexpected launchctl %v", args)
					return "", nil
				}
			})

			err := Install(Options{})
			if err == nil || !strings.Contains(err.Error(), c.msg) {
				t.Fatalf("Install() err = %v, want %q", err, c.msg)
			}
			if bootstrapCalls != 1 {
				t.Errorf("non-EIO error retried: bootstrap calls = %d, want 1", bootstrapCalls)
			}
			if len(h.sleeps) != 0 {
				t.Errorf("non-EIO error slept: %v", h.sleeps)
			}
		})
	}
}

// When launchd never drops the service before the timeout, every caller
// returns a clear timeout error naming the service and timeout, and never
// proceeds to bootstrap, kickstart or delete the plist.
func TestLaunchdUnloadTimeoutStopsCaller(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(*launchdHarness) string
		run   func() error
	}{
		{"install", func(*launchdHarness) string { return "" }, func() error { return Install(Options{}) }},
		{"restart", (*launchdHarness).standardPlist, Restart},
		{"start_mended", (*launchdHarness).backgroundPlist, Start},
		{"stop", (*launchdHarness).standardPlist, Stop},
		{"uninstall", (*launchdHarness).standardPlist, Uninstall},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newLaunchdHarness(t, func(args ...string) (string, error) {
				switch args[0] {
				case "print":
					return "state = SIGTERMed\n", nil
				case "bootout":
					return "", nil
				case "bootstrap", "kickstart":
					t.Errorf("%s continued to %v after unload timeout", c.name, args)
					return "", nil
				default:
					t.Fatalf("unexpected launchctl %v", args)
					return "", nil
				}
			})
			file := c.setup(h)

			err := c.run()
			if err == nil {
				t.Fatalf("%s succeeded despite stuck job", c.name)
			}
			if !strings.Contains(err.Error(), service()) || !strings.Contains(err.Error(), unloadTimeout.String()) {
				t.Errorf("%s err = %q, want service %q and timeout %s", c.name, err.Error(), service(), unloadTimeout)
			}
			if got := h.elapsed(); got != unloadTimeout {
				t.Errorf("%s waited %s, want exact %s", c.name, got, unloadTimeout)
			}
			if c.name == "uninstall" {
				if _, statErr := os.Stat(file); statErr != nil {
					t.Errorf("uninstall removed plist after unload timeout: %v", statErr)
				}
			}
		})
	}
}

// TOCTOU, bootout in-progress (errno 36), real bootout errors and missing
// launchctl binary are handled distinctly.
func TestLaunchdUnloadBootoutErrors(t *testing.T) {
	t.Run("toctou_exited_before_bootout", func(t *testing.T) {
		for _, msg := range []string{
			"Boot-out failed: 3: No such process",
			"Could not find service",
		} {
			t.Run(msg, func(t *testing.T) {
				prints := 0
				h := newLaunchdHarness(t, func(args ...string) (string, error) {
					switch args[0] {
					case "print":
						prints++
						if prints == 1 {
							return "state = running\n", nil
						}
						return "Could not find service", errLaunchctl(args, "Could not find service")
					case "bootout":
						return "", errLaunchctl(args, msg)
					case "bootstrap":
						return "", nil
					default:
						t.Fatalf("unexpected launchctl %v", args)
						return "", nil
					}
				})
				h.standardPlist()

				if err := Restart(); err != nil {
					t.Fatalf("Restart() failed on TOCTOU %q: %v", msg, err)
				}
				if len(h.sleeps) != 0 {
					t.Errorf("TOCTOU slept %v, want none", h.sleeps)
				}
				if !strings.HasPrefix(h.calls[len(h.calls)-1], "bootstrap ") {
					t.Errorf("calls = %v, want bootstrap after TOCTOU", h.calls)
				}

				// Stop() must also treat TOCTOU exit as unloaded instead of
				// surfacing bootout's ESRCH/not-found error.
				prints = 0
				h.sleeps = nil
				if err := Stop(); err != nil {
					t.Fatalf("Stop() failed on TOCTOU %q: %v", msg, err)
				}
				if len(h.sleeps) != 0 {
					t.Errorf("Stop() TOCTOU slept %v, want none", h.sleeps)
				}
			})
		}
	})

	t.Run("errno_36_in_progress_waits_for_drain", func(t *testing.T) {
		prints := 0
		h := newLaunchdHarness(t, func(args ...string) (string, error) {
			switch args[0] {
			case "print":
				prints++
				// 1: initial loaded(), 2: check after bootout err, 3: still draining, 4: gone
				if prints <= 3 {
					return "state = SIGTERMed\n", nil
				}
				return "Could not find service", errLaunchctl(args, "Could not find service")
			case "bootout":
				return "", errLaunchctl(args, "Boot-out failed: 36: Operation now in progress")
			case "bootstrap":
				return "", nil
			default:
				t.Fatalf("unexpected launchctl %v", args)
				return "", nil
			}
		})
		h.standardPlist()

		if err := Restart(); err != nil {
			t.Fatalf("Restart() failed on errno 36 in-progress: %v", err)
		}
		wantSleeps := []time.Duration{50 * time.Millisecond, 100 * time.Millisecond}
		if !slices.Equal(h.sleeps, wantSleeps) {
			t.Errorf("sleeps = %v, want %v", h.sleeps, wantSleeps)
		}
		if !strings.HasPrefix(h.calls[len(h.calls)-1], "bootstrap ") {
			t.Errorf("calls = %v, want bootstrap after drain", h.calls)
		}
	})

	t.Run("errno_36_in_progress_times_out", func(t *testing.T) {
		h := newLaunchdHarness(t, func(args ...string) (string, error) {
			switch args[0] {
			case "print":
				return "state = SIGTERMed\n", nil
			case "bootout":
				return "", errLaunchctl(args, "Boot-out failed: 36: Operation now in progress")
			case "bootstrap", "kickstart":
				t.Errorf("continued to %v after errno 36 timeout", args)
				return "", nil
			default:
				t.Fatalf("unexpected launchctl %v", args)
				return "", nil
			}
		})
		h.standardPlist()

		err := Restart()
		if err == nil || !strings.Contains(err.Error(), service()) {
			t.Fatalf("Restart() err = %v, want timeout naming %s", err, service())
		}
		if got := h.elapsed(); got != unloadTimeout {
			t.Errorf("waited %s, want %s", got, unloadTimeout)
		}
	})

	t.Run("real_bootout_error_fails_immediately", func(t *testing.T) {
		for _, c := range []struct {
			name string
			run  func() error
		}{
			{"install", func() error { return Install(Options{}) }},
			{"restart", Restart},
			{"stop", Stop},
			{"uninstall", Uninstall},
		} {
			t.Run(c.name, func(t *testing.T) {
				h := newLaunchdHarness(t, func(args ...string) (string, error) {
					switch args[0] {
					case "print":
						return "state = running\n", nil
					case "bootout":
						return "", errLaunchctl(args, "Boot-out failed: 1: Operation not permitted")
					case "bootstrap", "kickstart":
						t.Errorf("%s continued to %v after real bootout failure", c.name, args)
						return "", nil
					default:
						t.Fatalf("unexpected launchctl %v", args)
						return "", nil
					}
				})
				file := h.standardPlist()

				err := c.run()
				if err == nil || !strings.Contains(err.Error(), "Operation not permitted") {
					t.Fatalf("%s err = %v, want Operation not permitted", c.name, err)
				}
				if len(h.sleeps) != 0 {
					t.Errorf("%s slept %v on real bootout failure, want immediate failure", c.name, h.sleeps)
				}
				if c.name == "uninstall" {
					if _, statErr := os.Stat(file); statErr != nil {
						t.Errorf("uninstall deleted plist after bootout failure: %v", statErr)
					}
				}
			})
		}
	})

	t.Run("bootout_not_found_binary", func(t *testing.T) {
		prints := 0
		h := newLaunchdHarness(t, func(args ...string) (string, error) {
			switch args[0] {
			case "print":
				prints++
				return "state = running\n", nil
			case "bootout":
				return "", exec.ErrNotFound
			default:
				t.Fatalf("unexpected launchctl %v", args)
				return "", nil
			}
		})
		h.standardPlist()

		err := Stop()
		if !errors.Is(err, exec.ErrNotFound) {
			t.Fatalf("Stop() err = %v, want exec.ErrNotFound", err)
		}
		if prints != 1 {
			t.Errorf("print called %d times, want 1", prints)
		}
	})
}

// unloadTimeout scales up when MAGPIE_DRAIN is configured longer in the
// environment or the installed plist, and caps at unloadMaxTimeout without
// integer overflow.
func TestLaunchdUnloadTimeoutFollowsMagpieDrain(t *testing.T) {
	runTimeout := func(t *testing.T, envDrain, plistExtra string, op func() error) time.Duration {
		t.Helper()
		h := newLaunchdHarness(t, func(args ...string) (string, error) {
			switch args[0] {
			case "print":
				return "state = SIGTERMed\n", nil
			case "bootout":
				return "", nil
			default:
				t.Fatalf("unexpected launchctl %v", args)
				return "", nil
			}
		})
		if envDrain != "" {
			t.Setenv("MAGPIE_DRAIN", envDrain)
		}
		p := plist("/opt/magpie/magpie", []string{"serve"}, nil)
		if plistExtra != "" {
			p = strings.Replace(p, "</dict>\n</plist>", "<key>EnvironmentVariables</key><dict>"+plistExtra+"</dict>\n</dict>\n</plist>", 1)
		}
		h.writePlist(p)
		if err := op(); err == nil {
			t.Fatal("expected timeout error")
		}
		return h.elapsed()
	}

	if got := runTimeout(t, "", "", Stop); got != 30*time.Second {
		t.Errorf("default wait = %s, want 30s", got)
	}
	if got := runTimeout(t, "60", "", Stop); got != 75*time.Second {
		t.Errorf("MAGPIE_DRAIN=60 wait = %s, want 75s", got)
	}
	if got := runTimeout(t, "90s", "", Stop); got != 105*time.Second {
		t.Errorf("MAGPIE_DRAIN=90s wait = %s, want 105s", got)
	}
	if got := runTimeout(t, "", "<key>MAGPIE_DRAIN</key><string>45</string>", Stop); got != 60*time.Second {
		t.Errorf("plist MAGPIE_DRAIN=45 wait = %s, want 60s", got)
	}
	if got := runTimeout(t, "", "<key>MAGPIE_DRAIN</key>\n\t\t<string>50s</string>", Stop); got != 65*time.Second {
		t.Errorf("indented plist MAGPIE_DRAIN=50s wait = %s, want 65s", got)
	}
	// Re-installing overwrites the plist before unloading, so install preserves
	// the running job's MAGPIE_DRAIN from the previous plist.
	if got := runTimeout(t, "", "<key>MAGPIE_DRAIN</key><string>60</string>", func() error { return Install(Options{}) }); got != 75*time.Second {
		t.Errorf("reinstall over plist MAGPIE_DRAIN=60 wait = %s, want 75s", got)
	}
	// Very large or overflowing values cap safely at unloadMaxTimeout (5m).
	for _, v := range []string{"10m", "999999999999999999"} {
		if got := runTimeout(t, v, "", Stop); got != 5*time.Minute {
			t.Errorf("MAGPIE_DRAIN=%q wait = %s, want 5m cap", v, got)
		}
	}
	// Zero, negative and unparseable values keep default unloadTimeout.
	for _, v := range []string{"0", "-10", "-5s", "bogus"} {
		if got := runTimeout(t, v, "", Stop); got != 30*time.Second {
			t.Errorf("MAGPIE_DRAIN=%q wait = %s, want default 30s", v, got)
		}
	}
}

// End-to-end check through the real proc.Command("launchctl", ...) path using
// a stateful shell script fake on PATH (no internal hook overrides): exercises
// async bootout drain across install, restart, mended start, stop and
// uninstall.
func TestLaunchdAsyncDrainThroughExec(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake")
	}
	prevGoos, prevSelf, prevAuto, prevWiden := goos, self, autostartEnabled, widenPath
	t.Cleanup(func() { goos, self, autostartEnabled, widenPath = prevGoos, prevSelf, prevAuto, prevWiden })
	goos = "darwin"
	widenPath = func() {}
	self = func() (string, error) { return "/opt/magpie/magpie", nil }
	autostartEnabled = func() bool { return false }

	dir := t.TempDir()
	testenv.SetHome(t, filepath.Join(dir, "home"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "home", ".config"))
	t.Setenv("MAGPIE_DRAIN", "")

	bin := filepath.Join(dir, "bin")
	callsLog := filepath.Join(dir, "calls")
	stateFile := filepath.Join(dir, "state") // "loaded", "draining:N", or "unloaded"
	write(t, stateFile, "loaded")

	// Stateful fake launchctl: bootout transitions "loaded" -> "draining:2",
	// each subsequent print decrements the counter until "unloaded", and
	// bootstrap fails with errno 5 if called while still loaded/draining.
	testenv.Program(t, filepath.Join(bin, "launchctl"), `#!/bin/sh
d='`+dir+`'
s="$d/state"
echo "launchctl $*" >> "$d/calls"
cur="$(/bin/cat "$s" 2>/dev/null || echo unloaded)"
case "$1" in
print)
	case "$cur" in
	loaded)
		echo "state = running"
		exit 0
		;;
	draining:2)
		echo "draining:1" > "$s"
		echo "state = SIGTERMed"
		exit 0
		;;
	draining:1)
		echo "unloaded" > "$s"
		echo "state = SIGTERMed"
		exit 0
		;;
	*)
		echo "Could not find service"
		exit 113
		;;
	esac
	;;
bootout)
	if [ "$cur" = "unloaded" ]; then
		echo "Boot-out failed: 3: No such process"
		exit 3
	fi
	echo "draining:2" > "$s"
	exit 0
	;;
bootstrap)
	if [ "$cur" != "unloaded" ]; then
		echo "Bootstrap failed: 5: Input/output error"
		exit 5
	fi
	echo "loaded" > "$s"
	exit 0
	;;
kickstart)
	exit 0
	;;
esac
exit 0
`)
	t.Setenv("PATH", bin)

	uid := strconv.Itoa(os.Getuid())
	svc := "gui/" + uid + "/" + Label

	// 1. Install over a draining job must wait and avoid EIO 5.
	if err := Install(Options{}); err != nil {
		t.Fatalf("Install() over draining job failed: %v\ncalls:\n%s", err, strings.Join(calls(t, callsLog), "\n"))
	}

	// 2. Restart over a draining job must wait and call bootstrap, not kickstart.
	os.Remove(callsLog)
	if err := Restart(); err != nil {
		t.Fatalf("Restart() over draining job failed: %v\ncalls:\n%s", err, strings.Join(calls(t, callsLog), "\n"))
	}
	got := calls(t, callsLog)
	for _, c := range got {
		if strings.HasPrefix(c, "launchctl kickstart ") {
			t.Fatalf("Restart() called kickstart instead of waiting for unload:\n%s", strings.Join(got, "\n"))
		}
	}
	if !strings.HasPrefix(got[len(got)-1], "launchctl bootstrap ") {
		t.Fatalf("Restart() ended with %q, want bootstrap:\n%s", got[len(got)-1], strings.Join(got, "\n"))
	}

	// 3. Start mending an old Background plist must also wait and bootstrap.
	file := (launchd{}).file()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	write(t, file, strings.Replace(string(b), processType, oldProcessType, 1))
	os.Remove(callsLog)
	if err := Start(); err != nil {
		t.Fatalf("mended Start() over draining job failed: %v\ncalls:\n%s", err, strings.Join(calls(t, callsLog), "\n"))
	}
	got = calls(t, callsLog)
	for _, c := range got {
		if strings.HasPrefix(c, "launchctl kickstart ") {
			t.Fatalf("mended Start() called kickstart instead of waiting for unload:\n%s", strings.Join(got, "\n"))
		}
	}
	if !strings.HasPrefix(got[len(got)-1], "launchctl bootstrap ") {
		t.Fatalf("mended Start() ended with %q, want bootstrap:\n%s", got[len(got)-1], strings.Join(got, "\n"))
	}

	// 4. Stop must return only after the job is unloaded.
	os.Remove(callsLog)
	if err := Stop(); err != nil {
		t.Fatalf("Stop() failed: %v", err)
	}
	if st, _ := os.ReadFile(stateFile); strings.TrimSpace(string(st)) != "unloaded" {
		t.Fatalf("state after Stop() = %q, want unloaded (calls:\n%s)", strings.TrimSpace(string(st)), strings.Join(calls(t, callsLog), "\n"))
	}

	// 5. Reload, then Uninstall must wait until unloaded before returning.
	write(t, stateFile, "loaded")
	os.Remove(callsLog)
	if err := Uninstall(); err != nil {
		t.Fatalf("Uninstall() failed: %v", err)
	}
	if st, _ := os.ReadFile(stateFile); strings.TrimSpace(string(st)) != "unloaded" {
		t.Fatalf("state after Uninstall() = %q, want unloaded (svc=%s)", strings.TrimSpace(string(st)), svc)
	}
}
