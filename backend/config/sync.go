package config

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"time"
)

// SyncConfig drives the foundry-sync-worker, which copies connector
// tables into S3 snapshots.
type SyncConfig struct {
	HTTP ServiceHTTPConfig `koanf:"http"`
	// DataBucket holds the snapshots.
	DataBucket   string        `koanf:"data_bucket"`
	PollInterval time.Duration `koanf:"poll_interval"`
	// Lease is how long a claimed sync stays owned without a renewal.
	Lease time.Duration `koanf:"lease"`
	// Timeout bounds one attempt.
	Timeout time.Duration `koanf:"timeout"`
	// Concurrency is how many syncs one worker runs at once; its scratch
	// volume holds that many syncs' downloads and snapshot files.
	Concurrency int `koanf:"concurrency"`
	// MaxRunningPerWorkspace is how many syncs of one workspace run at once
	// across the workers, in each of two classes (event sources' syncs, and
	// the rest), so a workspace with many connectors can't hold every worker.
	MaxRunningPerWorkspace int   `koanf:"max_running_per_workspace"`
	MaxAttempts            int   `koanf:"max_attempts"`
	MaxRowsPerTable        int64 `koanf:"max_rows_per_table"`
	// MaxTableBytes caps one table's snapshot, uncompressed, for every kind.
	// At most MaxSnapshotBytes, so its gzip stays under S3's 5 GiB single PUT.
	MaxTableBytes int64 `koanf:"max_table_bytes"`
	// MaxSourceBytes caps the stored bytes of one file source table, which a
	// sync downloads to the worker's scratch volume.
	MaxSourceBytes int64 `koanf:"max_source_bytes"`
	// MaxConnectorBytes caps the stored bytes of the tables one file source
	// sync reads, which bounds its time; at least MaxSourceBytes.
	MaxConnectorBytes int64 `koanf:"max_connector_bytes"`
	// SchedulePoll is how often due connectors are queued, at most ScheduleBatch a tick.
	SchedulePoll  time.Duration `koanf:"schedule_poll"`
	ScheduleBatch int           `koanf:"schedule_batch"`
	// ReplacedSnapshotGrace is how long a replaced snapshot outlives its
	// replacement before the sweep may delete it: it covers a load that
	// resolved the table but has not pinned it yet.
	ReplacedSnapshotGrace time.Duration `koanf:"replaced_snapshot_grace"`
	// ChangeRetention is how long change batches are kept.
	ChangeRetention time.Duration `koanf:"change_retention"`
	// RefreshPoll is how often owed graph refreshes are queued.
	RefreshPoll time.Duration `koanf:"refresh_poll"`
}

// MaxSnapshotBytes is the most foundry.sync.max_table_bytes may be.
const MaxSnapshotBytes = 4 << 30

// validateLimits checks the byte limits connector tests and syncs share.
func (s SyncConfig) validateLimits() error {
	switch {
	case s.MaxTableBytes <= 0 || s.MaxTableBytes > MaxSnapshotBytes:
		return fmt.Errorf("foundry.sync.max_table_bytes must be positive and at most %d", int64(MaxSnapshotBytes))
	case s.MaxSourceBytes <= 0 || s.MaxConnectorBytes < s.MaxSourceBytes:
		return fmt.Errorf("foundry.sync.max_source_bytes must be positive and max_connector_bytes at least max_source_bytes")
	}
	return nil
}

// ConnectorsConfig holds the AES-256 keys that seal connector
// credentials. An empty CurrentKey turns connectors off; the previous key is
// kept while rows sealed under it remain.
type ConnectorsConfig struct {
	CurrentKeyID  string `koanf:"current_key_id"`
	CurrentKey    string `koanf:"current_key"`
	PreviousKeyID string `koanf:"previous_key_id"`
	PreviousKey   string `koanf:"previous_key"`
	// Kinds are the connector kinds the deployment offers, the same on every
	// plan. Name them where connectors are on; a connector of a kind left
	// out stays, can't sync, and starts again once the kind is back.
	Kinds []string `koanf:"kinds"`
	// AllowPrivateHosts lets database connectors dial loopback and private
	// addresses. Local installs only: hosted, it would open the host's own network to customers.
	AllowPrivateHosts bool `koanf:"allow_private_hosts"`
	// S3RoleARN is the foundry-connector role customers' S3 roles trust; the
	// backend and sync worker chain through it. Empty turns IAM role access
	// off, leaving access keys.
	S3RoleARN string `koanf:"s3_role_arn"`
	// SignInReturnTo are the site callbacks a connector sign-in may return
	// to, such as https://foundry.helix-db.com/connect/callback; each must
	// also be a redirect URI the broker (WorkOS) lists. Empty refuses every
	// sign-in.
	SignInReturnTo []string `koanf:"sign_in_return_to"`
	// GitHubAppInstallURL installs the GitHub App that signed-in GitHub
	// connectors read through, on an account or organization, for its private
	// repositories.
	GitHubAppInstallURL string `koanf:"github_app_install_url"`
}

// ConnectorKinds are every connector kind there is, in the order they show.
func ConnectorKinds() []string {
	return []string{"stripe", "workos", "posthog", "github", "linear", "calcom", "granola", "slack", "notion", "google", "databuddy",
		"attio", "postgres", "mysql", "s3", "sqlserver", "snowflake", "bigquery", "clickhouse", "mongodb", "oracle", "redshift",
		"databricks", "sap_hana", "salesforce", "atlassian", "microsoft365", "powerbi", "hubspot", "convex", "shopify", "klaviyo",
		"meta_ads", "google_ads", "microsoft_ads", "amazon_seller", "triple_whale", "paypal", "mollie", "sevdesk", "dealhub", "apollo",
		"rest", "ebay", "clay", "events", "sharepoint_server"}
}

var iamRoleARN = regexp.MustCompile(`^arn:aws:iam::\d{12}:role/[\w+=,.@/-]+$`)

// Enabled reports whether connector credentials can be sealed.
func (c ConnectorsConfig) Enabled() bool { return c.CurrentKey != "" }

func (c ConnectorsConfig) validate() error {
	if c.Enabled() && len(c.Kinds) == 0 {
		return fmt.Errorf("foundry.connectors.kinds must name the connector kinds the deployment offers")
	}
	known, seen := ConnectorKinds(), map[string]bool{}
	for _, kind := range c.Kinds {
		if !slices.Contains(known, kind) {
			return fmt.Errorf("foundry.connectors.kinds names unknown connector kind %q", kind)
		}
		if seen[kind] {
			return fmt.Errorf("foundry.connectors.kinds names %q twice", kind)
		}
		seen[kind] = true
	}
	if c.S3RoleARN != "" && !iamRoleARN.MatchString(c.S3RoleARN) {
		return fmt.Errorf("foundry.connectors.s3_role_arn must be an IAM role ARN, like arn:aws:iam::123456789012:role/name")
	}
	// The broker matches a sign-in's return_to to its redirect URIs exactly,
	// and with no query string.
	for _, callback := range c.SignInReturnTo {
		u, err := url.Parse(callback)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("foundry.connectors.sign_in_return_to %q must be an absolute URL with no query, such as "+
				"https://foundry.helix-db.com/connect/callback", callback)
		}
	}
	if install := c.GitHubAppInstallURL; install != "" {
		if u, err := url.Parse(install); err != nil || u.Scheme != "https" || u.Host == "" {
			return fmt.Errorf("foundry.connectors.github_app_install_url %q must be an https URL", install)
		}
	}
	if !c.Enabled() && c.CurrentKeyID == "" && c.PreviousKeyID == "" && c.PreviousKey == "" {
		return nil
	}
	if err := validateAESKey("foundry.connectors", "current", c.CurrentKeyID, c.CurrentKey, true); err != nil {
		return err
	}
	if err := validateAESKey("foundry.connectors", "previous", c.PreviousKeyID, c.PreviousKey, false); err != nil {
		return err
	}
	if c.PreviousKeyID != "" && c.PreviousKeyID == c.CurrentKeyID {
		return fmt.Errorf("foundry.connectors current and previous key ids must differ")
	}
	return nil
}
