package config

import (
	"fmt"
	"strings"
	"time"
)

// NotifyConfig drives the foundry-notify-worker, which emails people
// through the host's mail (ports.Mail): when an ontology's first draft
// they asked to load when ready has ended, loaded or not, and once, a day
// after they watched the sample draft one, to try Foundry on their own
// data. Its settings are checked where it runs (Validate).
type NotifyConfig struct {
	// SiteURL is the Foundry site's origin, such as
	// https://foundry.helix-db.com, which the emails link into.
	SiteURL string `koanf:"site_url"`
	// PollInterval is how often the worker looks for emails to send, then
	// sends those due.
	PollInterval time.Duration `koanf:"poll_interval"`
	// FollowUpAfter is how long after the sample's run its follow-up goes.
	// FollowUpWindow is how long after it the follow-up still may: a run
	// that ended longer ago gets none, so a first deploy emails no one about
	// old runs. It bounds, as well, how long a first draft's email waits for
	// its load to end.
	FollowUpAfter  time.Duration `koanf:"follow_up_after"`
	FollowUpWindow time.Duration `koanf:"follow_up_window"`
	// MaxAttempts is how many times an email is tried before it fails.
	MaxAttempts int `koanf:"max_attempts"`
}

// Validate checks the worker's settings where it runs; the
// foundry-notify-worker checks them as it starts, too.
func (n NotifyConfig) Validate() error {
	switch {
	case n.PollInterval <= 0 || n.MaxAttempts < 1:
		return fmt.Errorf("foundry.notify poll_interval and max_attempts must be positive")
	case n.FollowUpAfter <= 0 || n.FollowUpWindow <= n.FollowUpAfter:
		return fmt.Errorf("foundry.notify.follow_up_after must be positive, and follow_up_window longer than it")
	case n.SiteURL == "":
		return fmt.Errorf("foundry.notify.site_url must be set when 'foundry-notify-worker' is in tasks: the Foundry site's origin, such as https://foundry.helix-db.com")
	}
	switch origin, err := validatedApplicationOrigin(n.SiteURL); {
	case err != nil:
		return fmt.Errorf("foundry.notify.site_url: %w", err)
	case origin != n.SiteURL:
		return fmt.Errorf("foundry.notify.site_url %q must be an origin, such as https://foundry.helix-db.com, with no path", n.SiteURL)
	}
	return nil
}

// RemindersConfig drives the reminders a person asks for on Foundry's
// landing page, from a phone, to try Foundry on a computer
// (foundry_reminders, package reminder): the API takes them from the
// foundry-events door, for the site, and the foundry-notify-worker sends
// them on ports.TopicFoundryReminder. Every part reads it, so Config.Validate
// checks it everywhere.
type RemindersConfig struct {
	// SecretSHA256 is the lowercase hex SHA-256 of the secret the site sends
	// the door as its bearer (the site's FOUNDRY_REMINDERS_SECRET), so no
	// part of Foundry holds the secret itself. Empty, Foundry takes no new
	// reminder (FAILED_PRECONDITION, the door's 404); those already
	// scheduled are still sent.
	SecretSHA256 string `koanf:"secret_sha256"`
	// MaxNewPerHour is about how many addresses may start a schedule in an
	// hour, across the deployment: past it a request is refused
	// RESOURCE_EXHAUSTED. It bounds what a flood past the site's bot check
	// could send. Asking again while a schedule runs counts nothing.
	MaxNewPerHour int `koanf:"max_new_per_hour"`
	// MaxNewPerClientPerHour is how many schedules one client (the site's
	// key for a visitor's network address) may start in an hour: past it
	// its request is refused RESOURCE_EXHAUSTED, so one visitor can't spend
	// the hour's cap. It counts the addresses that client started or
	// started again within the hour.
	MaxNewPerClientPerHour int `koanf:"max_new_per_client_per_hour"`
	// GapDays are the days from each reminder to the next: the schedule
	// sends len(GapDays)+1 reminders in all, the first at the next weekday
	// 09:00 in the person's zone, each later one at the first weekday 09:00
	// on or after its gap (reminder.After).
	GapDays []int `koanf:"gap_days"`
	// MinGapDays is the least time, in days, from an address's last
	// reminder to the first of a new schedule it asks for once one ended or
	// stopped: however often it asks, an address gets at most one reminder
	// in that many days.
	MinGapDays int `koanf:"min_gap_days"`
}

// maxReminderGapDays bounds each gap: a reminder a year off reminds no one.
const maxReminderGapDays = 365

// Validate checks the reminders' settings.
func (r RemindersConfig) Validate() error {
	if r.SecretSHA256 != "" && (len(r.SecretSHA256) != 64 ||
		strings.IndexFunc(r.SecretSHA256, func(c rune) bool { return (c < '0' || c > '9') && (c < 'a' || c > 'f') }) >= 0) {
		return fmt.Errorf("foundry.reminders.secret_sha256 must be the lowercase hex SHA-256 of the site's secret (64 characters), or empty")
	}
	switch {
	case r.MaxNewPerHour < 1:
		return fmt.Errorf("foundry.reminders.max_new_per_hour must be positive")
	case r.MaxNewPerClientPerHour < 1 || r.MaxNewPerClientPerHour > r.MaxNewPerHour:
		return fmt.Errorf("foundry.reminders.max_new_per_client_per_hour must be 1 to max_new_per_hour")
	case r.MinGapDays < 1 || r.MinGapDays > maxReminderGapDays:
		return fmt.Errorf("foundry.reminders.min_gap_days must be 1 to %d", maxReminderGapDays)
	case len(r.GapDays) > 10:
		return fmt.Errorf("foundry.reminders.gap_days holds at most 10 gaps, for 11 reminders")
	}
	for _, days := range r.GapDays {
		if days < 1 || days > maxReminderGapDays {
			return fmt.Errorf("foundry.reminders.gap_days must each be 1 to %d days, not %d", maxReminderGapDays, days)
		}
	}
	return nil
}
