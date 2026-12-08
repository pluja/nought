// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"testing"
	"time"
)

func TestDaemonDefaults(t *testing.T) {
	c, err := Load(writeConfig(t, validTOML))
	if err != nil {
		t.Fatal(err)
	}
	if c.Daemon.SyncInterval() != DefaultSyncEvery || c.Daemon.NotifyMode() != NotifyCount || !c.Daemon.UseIdle() {
		t.Errorf("defaults: every %v, notify %q, idle %v", c.Daemon.SyncInterval(), c.Daemon.NotifyMode(), c.Daemon.UseIdle())
	}
}

func TestDaemonSettings(t *testing.T) {
	c, err := Load(writeConfig(t, validTOML+`
[daemon]
sync_every = "30m"
notify = "sender"
notify_command = "ntfy publish mail"
after_sync = "/home/me/bin/nou-hooks"
idle = false
`))
	if err != nil {
		t.Fatal(err)
	}
	d := c.Daemon
	if d.SyncInterval() != 30*time.Minute || d.NotifyMode() != NotifySender ||
		d.NotifyCommand != "ntfy publish mail" || d.AfterSync != "/home/me/bin/nou-hooks" || d.UseIdle() {
		t.Errorf("settings: %+v", d)
	}
}

func TestDaemonRejectsBadSettings(t *testing.T) {
	for _, bad := range []string{
		`sync_every = "0"`, // the daemon always syncs on a schedule
		`sync_every = "30s"`,
		`sync_every = "48h"`,
		`sync_every = "soon"`,
		`notify = "subject"`,
		`notify_command = "  "`,
		`after_sync = "a\u0007b"`,
	} {
		if _, err := Load(writeConfig(t, validTOML+"\n[daemon]\n"+bad+"\n")); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}
