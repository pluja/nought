// SPDX-License-Identifier: AGPL-3.0-or-later

package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/pluja/nought/internal/atomicfile"
	"github.com/pluja/nought/internal/ops"
)

// Service describes the user and system the daemon is set up to start for.
type Service struct {
	GOOS     string
	Getenv   func(string) string
	LookPath func(file string) (string, error) // finds a command on PATH
	Exe      string                            // the running nou: an absolute path
	UID      int                               // the user's id, for launchctl
	DryRun   bool
}

// ServiceOut reports what install or uninstall did, or would do.
type ServiceOut struct {
	Path     string     `json:"path"`
	Content  string     `json:"content,omitempty"` // the service file (install)
	Commands [][]string `json:"commands"`
	DryRun   bool       `json:"dry_run,omitempty"`
	Log      string     `json:"log,omitempty"` // where the daemon's output goes (install)
}

// Runner runs a command of the service manager (systemctl, launchctl).
type Runner func(ctx context.Context, argv []string) error

const (
	systemdUnit  = "nou.service"
	launchdLabel = "io.github.pluja.nought"
)

type step struct {
	argv []string
	// mayFail marks launchctl bootout, which fails when the agent is not
	// loaded: the state it is there to reach. Its output still shows.
	mayFail bool
	// retries is for launchctl bootstrap after a bootout, which may return
	// before the agent is gone.
	retries int
}

// manager is how one service manager starts the daemon.
type manager struct {
	tool    string // the command that manages it
	path    string
	content func(exe string, env []envVar) (string, error)
	install func(installed bool) []step
	stop    []step // uninstall, before the file is removed
	reload  []step // uninstall, after
	log     string
}

type envVar struct{ name, value string }

// Install starts the daemon at login, and now: it writes the service file
// and tells the service manager. Run again, it replaces the file and
// restarts the daemon.
func Install(ctx context.Context, s Service, run Runner) (ServiceOut, error) {
	m, err := s.manager()
	if err != nil {
		return ServiceOut{}, err
	}
	if _, err := s.LookPath(m.tool); err != nil {
		return ServiceOut{}, s.unsupported(m.tool + " is not on PATH")
	}
	exe := s.stableExe()
	if err := s.checkExe(exe); err != nil {
		return ServiceOut{}, err
	}
	env, err := s.environment()
	if err != nil {
		return ServiceOut{}, err
	}
	content, err := m.content(exe, env)
	if err != nil {
		return ServiceOut{}, err
	}
	installed, err := exists(m.path)
	if err != nil {
		return ServiceOut{}, err
	}
	steps := m.install(installed)
	out := ServiceOut{Path: m.path, Content: content, Commands: argvs(steps), DryRun: s.DryRun, Log: m.log}
	if s.DryRun {
		return out, nil
	}
	if err := atomicfile.WriteBytes(m.path, 0o600, []byte(content)); err != nil {
		return ServiceOut{}, fmt.Errorf("write %s: %w", m.path, err)
	}
	if err := runAll(ctx, run, steps); err != nil {
		return ServiceOut{}, fmt.Errorf("wrote %s, but %w", m.path, err)
	}
	return out, nil
}

// Uninstall stops the daemon and removes its service file.
func Uninstall(ctx context.Context, s Service, run Runner) (ServiceOut, error) {
	m, err := s.manager()
	if err != nil {
		return ServiceOut{}, err
	}
	installed, err := exists(m.path)
	if err != nil {
		return ServiceOut{}, err
	}
	if !installed {
		return ServiceOut{}, fmt.Errorf("not installed: there is no %s: %w", m.path, ops.ErrNotFound)
	}
	out := ServiceOut{Path: m.path, Commands: argvs(slices.Concat(m.stop, m.reload)), DryRun: s.DryRun}
	if s.DryRun {
		return out, nil
	}
	if err := runAll(ctx, run, m.stop); err != nil {
		return ServiceOut{}, err
	}
	if err := os.Remove(m.path); err != nil {
		return ServiceOut{}, err
	}
	if err := runAll(ctx, run, m.reload); err != nil {
		return ServiceOut{}, fmt.Errorf("removed %s, but %w", m.path, err)
	}
	return out, nil
}

func (s Service) manager() (manager, error) {
	if s.GOOS != "linux" && s.GOOS != "darwin" {
		return manager{}, s.unsupported("not on " + s.GOOS)
	}
	home := s.Getenv("HOME")
	if !filepath.IsAbs(home) || hasControl(home) {
		return manager{}, fmt.Errorf("HOME must be an absolute path: %w", ops.ErrUsage)
	}
	if s.GOOS == "darwin" {
		return launchd(home, s.UID), nil
	}
	configHome := s.Getenv("XDG_CONFIG_HOME")
	if !filepath.IsAbs(configHome) || hasControl(configHome) {
		configHome = filepath.Join(home, ".config")
	}
	return systemd(configHome), nil
}

// unsupported says how to start the daemon where install cannot.
func (s Service) unsupported(why string) error {
	return fmt.Errorf("%s: starting at login is set up only with systemd (Linux) and launchd (macOS); "+
		"elsewhere, have your system run %q daemon run at login: %w", why, s.Exe, ops.ErrUsage)
}

// systemd runs the daemon as a user service, restarted a minute after it
// stops on its own: that also retries what needs the user (no account
// yet, exit 2), so it starts once they fix it.
func systemd(configHome string) manager {
	systemctl := func(args ...string) step { return step{argv: append([]string{"systemctl", "--user"}, args...)} }
	return manager{
		tool: "systemctl",
		path: filepath.Join(configHome, "systemd", "user", systemdUnit),
		content: func(exe string, env []envVar) (string, error) {
			// systemd may expand $ in a command line; a path that has one
			// is too rare to quote for.
			if strings.Contains(exe, "$") {
				return "", fmt.Errorf("the path of nou has a $, which a systemd unit cannot hold: %q: %w", exe, ops.ErrUsage)
			}
			var b strings.Builder
			b.WriteString("# Written by nou daemon install; nou daemon uninstall removes it.\n" +
				"[Unit]\nDescription=nought: sync mail in the background\n\n[Service]\n" +
				"ExecStart=" + unitQuote(exe) + " daemon run\n")
			for _, v := range env {
				b.WriteString("Environment=" + unitQuote(v.name+"="+v.value) + "\n")
			}
			b.WriteString("Restart=on-failure\nRestartSec=60\n\n" +
				"[Install]\nWantedBy=default.target\n")
			return b.String(), nil
		},
		install: func(bool) []step {
			return []step{systemctl("daemon-reload"), systemctl("enable", systemdUnit), systemctl("restart", systemdUnit)}
		},
		stop:   []step{systemctl("disable", "--now", systemdUnit)},
		reload: []step{systemctl("daemon-reload")},
		log:    "journalctl --user -u nou",
	}
}

// unitQuote quotes a word for a unit file, where % starts a specifier.
func unitQuote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`).Replace(s) + `"`
}

// launchd runs the daemon as a LaunchAgent, restarted after a failure at
// most once a minute.
func launchd(home string, uid int) manager {
	domain := "gui/" + strconv.Itoa(uid)
	path := filepath.Join(home, "Library", "LaunchAgents", launchdLabel+".plist")
	logFile := filepath.Join(home, "Library", "Logs", "nought-daemon.log")
	bootout := step{argv: []string{"launchctl", "bootout", domain + "/" + launchdLabel}, mayFail: true}
	bootstrap := step{argv: []string{"launchctl", "bootstrap", domain, path}}
	return manager{
		tool: "launchctl",
		path: path,
		content: func(exe string, env []envVar) (string, error) {
			var b strings.Builder
			b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<!-- Written by nou daemon install; nou daemon uninstall removes it. -->
<plist version="1.0">
<dict>
	<key>Label</key>` + plistString(launchdLabel) + `
	<key>ProgramArguments</key>
	<array>` + plistString(exe) + plistString("daemon") + plistString("run") + `</array>
	<key>EnvironmentVariables</key>
	<dict>
`)
			for _, v := range env {
				b.WriteString("\t\t<key>" + v.name + "</key>" + plistString(v.value) + "\n")
			}
			b.WriteString(`	</dict>
	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key>
	<dict><key>SuccessfulExit</key><false/></dict>
	<key>ThrottleInterval</key><integer>60</integer>
	<key>StandardOutPath</key>` + plistString(logFile) + `
	<key>StandardErrorPath</key>` + plistString(logFile) + `
</dict>
</plist>
`)
			return b.String(), nil
		},
		install: func(installed bool) []step {
			if installed {
				return []step{bootout, {argv: bootstrap.argv, retries: 5}}
			}
			return []step{bootstrap}
		},
		stop: []step{bootout},
		log:  logFile,
	}
}

func plistString(s string) string {
	return "<string>" + strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s) + "</string>"
}

// environment is what the daemon needs from the shell it is installed
// from, which the service manager would not give it: where the data is,
// and the PATH that finds password_command, after_sync and nou itself.
// Relative PATH entries are left out: they would resolve elsewhere.
func (s Service) environment() ([]envVar, error) {
	var env []envVar
	for _, name := range []string{"NOUGHT_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME"} {
		if v := s.Getenv(name); filepath.IsAbs(v) {
			env = append(env, envVar{name, v})
		}
	}
	var path []string
	for _, dir := range filepath.SplitList(s.Getenv("PATH")) {
		if filepath.IsAbs(dir) {
			path = append(path, dir)
		}
	}
	if len(path) > 0 {
		env = append(env, envVar{"PATH", strings.Join(path, string(filepath.ListSeparator))})
	}
	for _, v := range env {
		if hasControl(v.value) {
			return nil, fmt.Errorf("%s has a control character, which a service file cannot hold: %w", v.name, ops.ErrUsage)
		}
	}
	return env, nil
}

// stableExe is the nou on PATH if it is the running one: a package
// manager's is often a link to a versioned file that an upgrade removes.
// Otherwise, or if either cannot be read, it is the running one.
func (s Service) stableExe() string {
	onPath, err := s.LookPath("nou") // never relative: exec.ErrDot
	if err != nil {
		return s.Exe
	}
	a, errA := os.Stat(onPath)
	b, errB := os.Stat(s.Exe)
	if errA != nil || errB != nil || !os.SameFile(a, b) {
		return s.Exe
	}
	return onPath
}

// checkExe refuses a nou that would not be there at the next login: a
// temporary build (go run), or one in the temporary folder.
func (s Service) checkExe(exe string) error {
	if !filepath.IsAbs(exe) || hasControl(exe) {
		return fmt.Errorf("the path of nou must be absolute, without control characters: %q: %w", exe, ops.ErrUsage)
	}
	tmp := s.Getenv("TMPDIR") // as os.TempDir, on Linux and macOS
	if tmp == "" {
		tmp = "/tmp"
	}
	temporary := strings.HasPrefix(exe, filepath.Clean(tmp)+string(filepath.Separator))
	for _, elem := range strings.Split(filepath.ToSlash(exe), "/") {
		temporary = temporary || strings.HasPrefix(elem, "go-build")
	}
	if temporary {
		return fmt.Errorf("%s is a temporary build (go run?): install nou, then run its install: %w", exe, ops.ErrUsage)
	}
	return nil
}

func hasControl(s string) bool { return strings.ContainsFunc(s, unicode.IsControl) }

func exists(path string) (bool, error) {
	_, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func argvs(steps []step) [][]string {
	out := make([][]string, len(steps))
	for i, st := range steps {
		out[i] = st.argv
	}
	return out
}

func runAll(ctx context.Context, run Runner, steps []step) error {
	for _, st := range steps {
		err := run(ctx, st.argv)
		for range st.retries {
			if err == nil || !sleep(ctx, time.Second) {
				break
			}
			err = run(ctx, st.argv)
		}
		if err != nil && !st.mayFail {
			return fmt.Errorf("%s: %w", strings.Join(st.argv, " "), err)
		}
	}
	return nil
}
