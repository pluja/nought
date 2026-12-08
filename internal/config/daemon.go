// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"strings"
	"time"
)

// Daemon holds the settings of the background process (nou daemon run).
type Daemon struct {
	// SyncEvery is the time between syncs: a Go duration like "10m" (the
	// default).
	SyncEvery string `toml:"sync_every,omitempty"`
	// Notify announces new inbox mail: "count" (the default), "sender" or
	// "off". Subjects are never shown.
	Notify string `toml:"notify,omitempty"`
	// NotifyCommand replaces the system's notifier; it runs as
	// <command> <title> <text>, split into words without a shell.
	NotifyCommand string `toml:"notify_command,omitempty"`
	// AfterSync runs through the shell, as password_command does, after a
	// sync that archived new mail.
	AfterSync string `toml:"after_sync,omitempty"`
	// Idle waits for changes with IMAP IDLE between syncs (default true),
	// at the cost of a connection the provider sees open.
	Idle *bool `toml:"idle,omitempty"`
}

// UseIdle reports whether to wait for changes with IMAP IDLE.
func (d Daemon) UseIdle() bool { return d.Idle == nil || *d.Idle }

// Notification modes for Daemon.Notify.
const (
	NotifyCount  = "count"
	NotifySender = "sender"
	NotifyOff    = "off"
)

// SyncInterval returns the time between syncs; Validate has checked it.
func (d Daemon) SyncInterval() time.Duration {
	if d.SyncEvery == "" {
		return DefaultSyncEvery
	}
	v, _ := time.ParseDuration(d.SyncEvery)
	return v
}

// NotifyMode returns how new mail is announced.
func (d Daemon) NotifyMode() string {
	if d.Notify == "" {
		return NotifyCount
	}
	return d.Notify
}

func (d Daemon) validate() error {
	if s := d.SyncEvery; s != "" {
		v, err := time.ParseDuration(s)
		if err != nil || v < MinSyncEvery || v > MaxSyncEvery {
			return fmt.Errorf("daemon sync_every %q: use a duration like \"10m\" between %v and %v", s, MinSyncEvery, MaxSyncEvery)
		}
	}
	switch d.Notify {
	case "", NotifyCount, NotifySender, NotifyOff:
	default:
		return fmt.Errorf("daemon notify %q: use %q, %q or %q", d.Notify, NotifyCount, NotifySender, NotifyOff)
	}
	for name, command := range map[string]string{"notify_command": d.NotifyCommand, "after_sync": d.AfterSync} {
		if command != "" && (strings.TrimSpace(command) == "" || hasControl(command)) {
			return fmt.Errorf("daemon %s: must be a command line", name)
		}
	}
	return nil
}
