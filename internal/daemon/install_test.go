// SPDX-License-Identifier: AGPL-3.0-or-later

package daemon

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pluja/nought/internal/ops"
)

const testExe = "/opt/nou/bin/nou"

// always is a failure count for a command that never works.
const always = 1 << 20

// recorder stands in for systemctl and launchctl: it records each command,
// and fails those in fail as many times as given.
type recorder struct {
	ran  [][]string
	fail map[string]int
	// seen reports, for each command, whether the service file existed.
	seen []bool
	path string
}

func (r *recorder) run(_ context.Context, argv []string) error {
	r.ran = append(r.ran, argv)
	_, err := os.Stat(r.path)
	r.seen = append(r.seen, err == nil)
	if command := strings.Join(argv, " "); r.fail[command] > 0 {
		r.fail[command]--
		return errors.New("exit status 1")
	}
	return nil
}

// service is a user of goos with env, where systemctl and launchctl are
// on PATH and nou is not.
func service(t *testing.T, goos string, env map[string]string) Service {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("services are set up only on Linux and macOS, with their paths")
	}
	return Service{GOOS: goos, Exe: testExe, UID: 501, Getenv: func(k string) string { return env[k] },
		LookPath: func(file string) (string, error) {
			if file == "systemctl" || file == "launchctl" {
				return "/usr/bin/" + file, nil
			}
			return "", exec.ErrNotFound
		}}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestInstallSystemd(t *testing.T) {
	home := t.TempDir()
	s := service(t, "linux", map[string]string{
		"HOME":        home,
		"NOUGHT_HOME": "/srv/mail 100%",
		"PATH":        "/home/me/go/bin::bin:/usr/bin",
	})
	path := filepath.Join(home, ".config", "systemd", "user", "nou.service")
	r := &recorder{path: path}
	out, err := Install(t.Context(), s, r.run)
	if err != nil {
		t.Fatal(err)
	}
	want := `# Written by nou daemon install; nou daemon uninstall removes it.
[Unit]
Description=nought: sync mail in the background

[Service]
ExecStart="/opt/nou/bin/nou" daemon run
Environment="NOUGHT_HOME=/srv/mail 100%%"
Environment="PATH=/home/me/go/bin:/usr/bin"
Restart=on-failure
RestartSec=60

[Install]
WantedBy=default.target
`
	if got := readFile(t, path); got != want {
		t.Errorf("unit:\n%s\nwant:\n%s", got, want)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("unit mode = %v, %v; want 0600", fi.Mode().Perm(), err)
	}
	wantRan := [][]string{
		{"systemctl", "--user", "daemon-reload"},
		{"systemctl", "--user", "enable", "nou.service"},
		{"systemctl", "--user", "restart", "nou.service"},
	}
	if !reflect.DeepEqual(r.ran, wantRan) || !reflect.DeepEqual(out.Commands, wantRan) {
		t.Errorf("ran %q, reported %q; want %q", r.ran, out.Commands, wantRan)
	}
	if out.Path != path || out.Content != want || out.Log != "journalctl --user -u nou" {
		t.Errorf("out = %+v", out)
	}
}

func TestInstallSystemdFollowsXDGConfigHome(t *testing.T) {
	home, config := t.TempDir(), t.TempDir()
	for _, tt := range []struct{ value, wantDir string }{
		{config, config},
		{"relative/config", filepath.Join(home, ".config")}, // the XDG spec ignores relative paths
	} {
		s := service(t, "linux", map[string]string{"HOME": home, "XDG_CONFIG_HOME": tt.value, "XDG_DATA_HOME": tt.value})
		r := &recorder{}
		out, err := Install(t.Context(), s, r.run)
		if err != nil {
			t.Fatal(err)
		}
		if want := filepath.Join(tt.wantDir, "systemd", "user", "nou.service"); out.Path != want {
			t.Errorf("XDG_CONFIG_HOME=%s: path %s, want %s", tt.value, out.Path, want)
		}
		carried := strings.Contains(out.Content, `Environment="XDG_CONFIG_HOME=`+tt.value+`"`) &&
			strings.Contains(out.Content, `Environment="XDG_DATA_HOME=`+tt.value+`"`)
		if carried != filepath.IsAbs(tt.value) {
			t.Errorf("XDG_CONFIG_HOME=%s: carried into the unit: %v\n%s", tt.value, carried, out.Content)
		}
	}
}

func TestInstallLaunchd(t *testing.T) {
	home := t.TempDir()
	s := service(t, "darwin", map[string]string{"HOME": home, "NOUGHT_HOME": "/Users/me/<mail> & co", "PATH": "/opt/homebrew/bin:/usr/bin"})
	path := filepath.Join(home, "Library", "LaunchAgents", "io.github.pluja.nought.plist")
	logFile := filepath.Join(home, "Library", "Logs", "nought-daemon.log")
	r := &recorder{path: path}
	out, err := Install(t.Context(), s, r.run)
	if err != nil {
		t.Fatal(err)
	}
	want := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<!-- Written by nou daemon install; nou daemon uninstall removes it. -->
<plist version="1.0">
<dict>
	<key>Label</key><string>io.github.pluja.nought</string>
	<key>ProgramArguments</key>
	<array><string>/opt/nou/bin/nou</string><string>daemon</string><string>run</string></array>
	<key>EnvironmentVariables</key>
	<dict>
		<key>NOUGHT_HOME</key><string>/Users/me/&lt;mail&gt; &amp; co</string>
		<key>PATH</key><string>/opt/homebrew/bin:/usr/bin</string>
	</dict>
	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key>
	<dict><key>SuccessfulExit</key><false/></dict>
	<key>ThrottleInterval</key><integer>60</integer>
	<key>StandardOutPath</key><string>` + logFile + `</string>
	<key>StandardErrorPath</key><string>` + logFile + `</string>
</dict>
</plist>
`
	if got := readFile(t, path); got != want {
		t.Errorf("plist:\n%s\nwant:\n%s", got, want)
	}
	bootstrap := []string{"launchctl", "bootstrap", "gui/501", path}
	if want := [][]string{bootstrap}; !reflect.DeepEqual(r.ran, want) {
		t.Errorf("first install ran %q, want %q", r.ran, want)
	}
	if out.Log != logFile {
		t.Errorf("log = %q, want %q", out.Log, logFile)
	}

	// Again: the loaded agent is booted out first, and that may fail (it
	// is not loaded after a logout, say). bootout may return before the
	// agent is gone: bootstrap fails until it is.
	synctest.Test(t, func(t *testing.T) {
		r := &recorder{path: path, fail: map[string]int{
			"launchctl bootout gui/501/io.github.pluja.nought": always,
			"launchctl bootstrap gui/501 " + path:              2,
		}}
		start := time.Now()
		if _, err := Install(t.Context(), s, r.run); err != nil {
			t.Fatal(err)
		}
		bootout := []string{"launchctl", "bootout", "gui/501/io.github.pluja.nought"}
		if want := [][]string{bootout, bootstrap, bootstrap, bootstrap}; !reflect.DeepEqual(r.ran, want) {
			t.Errorf("second install ran %q, want %q", r.ran, want)
		}
		if waited := time.Since(start); waited != 2*time.Second {
			t.Errorf("waited %v between tries, want 2s", waited)
		}
	})

	// A bootstrap that keeps failing is an error, after a few tries.
	synctest.Test(t, func(t *testing.T) {
		r := &recorder{path: path, fail: map[string]int{"launchctl bootstrap gui/501 " + path: always}}
		if _, err := Install(t.Context(), s, r.run); err == nil || !strings.Contains(err.Error(), "launchctl bootstrap") {
			t.Errorf("err = %v", err)
		}
		if len(r.ran) != 7 {
			t.Errorf("ran %d commands, want bootout and 6 bootstraps", len(r.ran))
		}
	})
}

func TestInstallDryRunAgrees(t *testing.T) {
	for _, goos := range []string{"linux", "darwin"} {
		home := t.TempDir()
		s := service(t, goos, map[string]string{"HOME": home, "PATH": "/usr/bin"})
		s.DryRun = true
		r := &recorder{}
		dry, err := Install(t.Context(), s, r.run)
		if err != nil {
			t.Fatal(err)
		}
		if r.ran != nil {
			t.Errorf("%s: dry run ran %q", goos, r.ran)
		}
		if entries, _ := os.ReadDir(home); len(entries) > 0 {
			t.Errorf("%s: dry run wrote %v", goos, entries)
		}
		s.DryRun = false
		done, err := Install(t.Context(), s, r.run)
		if err != nil {
			t.Fatal(err)
		}
		if dry.DryRun = false; !reflect.DeepEqual(dry, done) {
			t.Errorf("%s: dry run %+v\nreal run %+v", goos, dry, done)
		}
	}
}

func TestInstallRefuses(t *testing.T) {
	home := t.TempDir()
	ok := map[string]string{"HOME": home}
	with := func(k, v string) map[string]string {
		env := map[string]string{"HOME": home}
		env[k] = v
		return env
	}
	tests := []struct {
		name, goos, exe string
		env             map[string]string
		want            string
	}{
		{"go run", "linux", "/home/me/.cache/go-build1234/b001/exe/nou", ok, "temporary build"},
		{"temporary folder", "linux", "/tmp/nou", ok, "temporary build"},
		{"TMPDIR", "darwin", "/var/folders/x/T/nou", with("TMPDIR", "/var/folders/x/T/"), "temporary build"},
		{"relative", "linux", "bin/nou", ok, "must be absolute"},
		{"newline in path", "linux", "/opt/nou\nExecStartPre=/bin/evil", ok, "must be absolute"},
		{"$ in path", "linux", "/opt/$HOME/nou", ok, "cannot hold"},
		{"windows", "windows", testExe, ok, "not on windows: starting at login is set up only with systemd (Linux) and launchd (macOS)"},
		{"freebsd", "freebsd", testExe, ok, "only with systemd (Linux) and launchd (macOS); elsewhere, have your system run"},
		{"no home", "linux", testExe, map[string]string{}, "HOME must be"},
		{"newline in NOUGHT_HOME", "linux", testExe, with("NOUGHT_HOME", "/srv\n[Service]"), "NOUGHT_HOME has a control character"},
		{"newline in PATH", "darwin", testExe, with("PATH", "/usr/bin\n"), "PATH has a control character"},
	}
	for _, tt := range tests {
		s := service(t, tt.goos, tt.env)
		s.Exe = tt.exe
		r := &recorder{}
		_, err := Install(t.Context(), s, r.run)
		if !errors.Is(err, ops.ErrUsage) || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want usage error with %q", tt.name, err, tt.want)
		}
		if r.ran != nil {
			t.Errorf("%s: ran %q", tt.name, r.ran)
		}
	}
	// Linux without systemd (Alpine, Void, WSL): nothing is written.
	s := service(t, "linux", ok)
	s.LookPath = func(string) (string, error) { return "", exec.ErrNotFound }
	if _, err := Install(t.Context(), s, (&recorder{}).run); !errors.Is(err, ops.ErrUsage) ||
		!strings.Contains(err.Error(), "systemctl is not on PATH: starting at login is set up only") {
		t.Errorf("no systemctl: err = %v", err)
	}
	if entries, _ := os.ReadDir(home); len(entries) > 0 {
		t.Errorf("wrote %v", entries)
	}
}

func TestInstallReportsAFailedCommand(t *testing.T) {
	home := t.TempDir()
	r := &recorder{fail: map[string]int{"systemctl --user enable nou.service": always}}
	_, err := Install(t.Context(), service(t, "linux", map[string]string{"HOME": home}), r.run)
	if err == nil || !strings.Contains(err.Error(), "but systemctl --user enable nou.service: exit status 1") {
		t.Fatalf("err = %v", err)
	}
	if len(r.ran) != 2 {
		t.Errorf("ran %q; want to stop at the failure", r.ran)
	}
}

func TestUninstallSystemd(t *testing.T) {
	home := t.TempDir()
	s := service(t, "linux", map[string]string{"HOME": home})
	path := filepath.Join(home, ".config", "systemd", "user", "nou.service")
	if _, err := Install(t.Context(), s, (&recorder{}).run); err != nil {
		t.Fatal(err)
	}
	r := &recorder{path: path}
	out, err := Uninstall(t.Context(), s, r.run)
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"systemctl", "--user", "disable", "--now", "nou.service"}, {"systemctl", "--user", "daemon-reload"}}
	if !reflect.DeepEqual(r.ran, want) || !reflect.DeepEqual(out.Commands, want) {
		t.Errorf("ran %q, reported %q; want %q", r.ran, out.Commands, want)
	}
	// Stopped while the unit is there, reloaded once it is gone.
	if !reflect.DeepEqual(r.seen, []bool{true, false}) {
		t.Errorf("unit present at each command: %v, want [true false]", r.seen)
	}
	if out.Path != path {
		t.Errorf("path = %q, want %q", out.Path, path)
	}
}

func TestUninstallLaunchd(t *testing.T) {
	home := t.TempDir()
	s := service(t, "darwin", map[string]string{"HOME": home})
	if _, err := Install(t.Context(), s, (&recorder{}).run); err != nil {
		t.Fatal(err)
	}
	// An agent that is not loaded has nothing to boot out.
	path := filepath.Join(home, "Library", "LaunchAgents", "io.github.pluja.nought.plist")
	r := &recorder{path: path, fail: map[string]int{"launchctl bootout gui/501/io.github.pluja.nought": always}}
	if _, err := Uninstall(t.Context(), s, r.run); err != nil {
		t.Fatal(err)
	}
	if want := [][]string{{"launchctl", "bootout", "gui/501/io.github.pluja.nought"}}; !reflect.DeepEqual(r.ran, want) {
		t.Errorf("ran %q, want %q", r.ran, want)
	}
	if !reflect.DeepEqual(r.seen, []bool{true}) {
		t.Errorf("plist present at bootout: %v, want it removed after", r.seen)
	}
	if ok, _ := exists(path); ok {
		t.Error("the plist is still there")
	}
}

func TestUninstallKeepsTheFileWhenStopFails(t *testing.T) {
	home := t.TempDir()
	s := service(t, "linux", map[string]string{"HOME": home})
	out, err := Install(t.Context(), s, (&recorder{}).run)
	if err != nil {
		t.Fatal(err)
	}
	r := &recorder{fail: map[string]int{"systemctl --user disable --now nou.service": always}}
	if _, err := Uninstall(t.Context(), s, r.run); err == nil {
		t.Fatal("no error")
	}
	if ok, _ := exists(out.Path); !ok {
		t.Error("the unit was removed while the service may still run")
	}
}

func TestUninstallDryRunAndNotInstalled(t *testing.T) {
	home := t.TempDir()
	s := service(t, "linux", map[string]string{"HOME": home})
	r := &recorder{}
	if _, err := Uninstall(t.Context(), s, r.run); !errors.Is(err, ops.ErrNotFound) {
		t.Errorf("not installed: err = %v, want not found", err)
	}
	installed, err := Install(t.Context(), s, r.run)
	if err != nil {
		t.Fatal(err)
	}
	r = &recorder{}
	s.DryRun = true
	out, err := Uninstall(t.Context(), s, r.run)
	if err != nil {
		t.Fatal(err)
	}
	if r.ran != nil || !out.DryRun || len(out.Commands) != 2 {
		t.Errorf("dry run ran %q, reported %+v", r.ran, out)
	}
	if ok, _ := exists(installed.Path); !ok {
		t.Error("dry run removed the unit")
	}
}

// A nou on PATH that is the running one, through a link, is the one the
// service runs: the link outlives an upgrade, the file it points to not.
func TestInstallRunsTheNouOnPath(t *testing.T) {
	dir := t.TempDir()
	running := filepath.Join(dir, "Cellar", "nou", "1.2", "bin", "nou")
	link := filepath.Join(dir, "bin", "nou")
	other := filepath.Join(dir, "other", "nou")
	for _, f := range []string{running, other} {
		if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(f), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(running, link); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ onPath, want string }{
		{link, link},     // the same file: the link
		{other, running}, // another nou: the running one
		{"", running},    // none on PATH
	} {
		s := service(t, "linux", map[string]string{"HOME": dir, "TMPDIR": "/nonexistent"})
		s.Exe, s.DryRun = running, true
		s.LookPath = func(file string) (string, error) {
			if file == "nou" && tt.onPath != "" {
				return tt.onPath, nil
			}
			if file == "nou" {
				return "", exec.ErrNotFound
			}
			return "/usr/bin/" + file, nil
		}
		out, err := Install(t.Context(), s, (&recorder{}).run)
		if err != nil {
			t.Fatal(err)
		}
		if want := "ExecStart=" + unitQuote(tt.want) + " daemon run\n"; !strings.Contains(out.Content, want) {
			t.Errorf("nou on PATH %q: unit has no %q:\n%s", tt.onPath, want, out.Content)
		}
	}
}
