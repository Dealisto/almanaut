// Package config loads runtime configuration from environment variables.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// DefaultAddr is shared by server startup and the standalone health probe.
const DefaultAddr = ":8080"

// Config holds the runtime configuration for the server.
type Config struct {
	DiscoverySources     []DiscoverySource // engine sources loaded from a file or legacy environment settings
	Addr                 string            // TCP listen address, e.g. ":8080"
	DataDir              string            // directory holding the SQLite database and exports
	DockerSocket         string            // path to the Docker or Podman compatibility socket for discovery
	NetworkScanEnabled   bool              // whether the opt-in subnet scan is exposed
	ScanSubnet           string            // default subnet (CIDR) pre-filled in the scan form
	ProxmoxURL           string            // Proxmox VE API base URL, e.g. https://pve.lan:8006
	ProxmoxToken         string            // Proxmox API token "user@realm!tokenid=secret"
	ProxmoxInsecure      bool              // skip TLS verification (self-signed Proxmox cert)
	XenOrchestraURL      string            // Xen Orchestra base URL; discovery is enabled with a token
	XenOrchestraToken    string            // authenticationToken cookie value
	XenOrchestraInsecure bool              // skip TLS verification for a self-signed certificate
	AuthUser             string            // ALMANAUT_AUTH_USER — username for the initial admin seeded at first startup
	AuthPass             string            // ALMANAUT_AUTH_PASS — password for the initial admin (else a random one is logged)
	SecureCookies        bool              // force the Secure flag on cookies (set behind a TLS-terminating proxy)
	ResetAdmin           bool              // ALMANAUT_RESET_ADMIN — reset the admin password at startup (lockout recovery)

	BackupDir              string        // empty disables scheduled database snapshots
	BackupInterval         time.Duration // delay between scheduled snapshots
	BackupTimeout          time.Duration // maximum time for a snapshot and verification
	BackupRetentionTimeout time.Duration // maximum time for cleanup after publishing a snapshot
	BackupKeep             int           // verified managed snapshots retained

	NtfyURL                 string        // ALMANAUT_NTFY_URL — ntfy topic URL; empty disables notifications
	NtfyToken               string        // ALMANAUT_NTFY_TOKEN — optional bearer for a protected topic
	DiscordWebhookURL       string        // ALMANAUT_DISCORD_WEBHOOK_URL — Discord incoming-webhook URL; empty disables the channel
	AutomationControl       bool          // ALMANAUT_AUTOMATION_CONTROL enables dedicated helper pairings
	AutomationAlertInterval time.Duration // ALMANAUT_AUTOMATION_ALERT_INTERVAL — time between automation health checks
	NotifyWithinDays        int           // ALMANAUT_NOTIFY_WITHIN_DAYS — "expiring soon" window
	NotifyInterval          time.Duration // ALMANAUT_NOTIFY_INTERVAL — how often the scheduler checks

	WebhooksEnabled    bool          // ALMANAUT_WEBHOOKS_ENABLED — master switch for outbound webhooks
	WebhookTimeout     time.Duration // ALMANAUT_WEBHOOK_TIMEOUT — per-delivery HTTP timeout
	WebhookMaxAttempts int           // ALMANAUT_WEBHOOK_MAX_ATTEMPTS — delivery attempts before giving up

	KumaURL      string // ALMANAUT_KUMA_URL — Uptime Kuma base URL; with user+pass, enables the monitor sync
	KumaUser     string // ALMANAUT_KUMA_USER — Kuma username (socket.io login; API keys don't cover monitor CRUD)
	KumaPass     string // ALMANAUT_KUMA_PASS — Kuma password (or _FILE)
	KumaInsecure bool   // ALMANAUT_KUMA_INSECURE — skip TLS verification (self-signed cert)

	LivenessEnabled  bool          // ALMANAUT_LIVENESS_ENABLED — master switch for TCP liveness checks
	LivenessInterval time.Duration // ALMANAUT_LIVENESS_INTERVAL — time between check passes
	LivenessTimeout  time.Duration // ALMANAUT_LIVENESS_TIMEOUT — per-address TCP dial timeout

	CertProbeEnabled  bool          // ALMANAUT_CERT_PROBE_ENABLED — master switch for the scheduled cert-probe job
	CertProbeInterval time.Duration // ALMANAUT_CERT_PROBE_INTERVAL — time between scheduled probe passes
	CertProbeTimeout  time.Duration // ALMANAUT_CERT_PROBE_TIMEOUT — per-endpoint TLS dial timeout

	DiscoveryDockerInterval       time.Duration // ALMANAUT_DISCOVERY_DOCKER_INTERVAL — >0 enables scheduled Docker / Podman discovery
	DiscoveryNetworkInterval      time.Duration // ALMANAUT_DISCOVERY_NETWORK_INTERVAL — >0 enables scheduled network discovery (also needs the network scan enabled + a subnet)
	DiscoveryXenOrchestraInterval time.Duration // ALMANAUT_DISCOVERY_XO_INTERVAL — >0 enables scheduled Xen Orchestra discovery
	DiscoveryProxmoxInterval      time.Duration // ALMANAUT_DISCOVERY_PROXMOX_INTERVAL — >0 enables scheduled Proxmox discovery (also needs Proxmox configured)

	StaleAfterDays int // ALMANAUT_STALE_AFTER_DAYS — inventory-health staleness window in days (0 disables the stale-entity rule)

	AuthAuditRetentionDays int // ALMANAUT_AUTH_AUDIT_RETENTION_DAYS — days to keep auth audit events (0 keeps forever)

	ProxyAuthHeader        string // ALMANAUT_PROXY_AUTH_HEADER — identity header from a trusted reverse proxy (e.g. "Remote-User"); empty disables SSO
	ProxyAuthAllowlist     string // ALMANAUT_PROXY_AUTH_ALLOWLIST — comma-separated proxy IPs/CIDRs the header is trusted from
	ProxyAuthAutoProvision bool   // ALMANAUT_PROXY_AUTH_AUTOPROVISION — create a local user for an unknown proxy identity (default off)
	ProxyAuthDefaultRole   string // ALMANAUT_PROXY_AUTH_DEFAULT_ROLE — role for auto-provisioned users (default "viewer")
}

// Load reads configuration from the environment, falling back to defaults. It
// rejects unreadable secrets and invalid explicit discovery source files rather
// than silently disabling or partially configuring integrations.
func Load() (Config, error) {
	sourceFile := os.Getenv("ALMANAUT_DISCOVERY_SOURCES_FILE")
	var proxmoxToken, xenOrchestraToken string
	if sourceFile == "" {
		var err error
		proxmoxToken, err = secretFromEnv("ALMANAUT_PROXMOX_TOKEN")
		if err != nil {
			return Config{}, err
		}
		xenOrchestraToken, err = secretFromEnv("ALMANAUT_XO_TOKEN")
		if err != nil {
			return Config{}, err
		}
	}

	authPass, err := secretFromEnv("ALMANAUT_AUTH_PASS")
	if err != nil {
		return Config{}, err
	}
	ntfyToken, err := secretFromEnv("ALMANAUT_NTFY_TOKEN")
	if err != nil {
		return Config{}, err
	}
	discordWebhookURL, err := secretFromEnv("ALMANAUT_DISCORD_WEBHOOK_URL")
	if err != nil {
		return Config{}, err
	}
	kumaPass, err := secretFromEnv("ALMANAUT_KUMA_PASS")
	if err != nil {
		return Config{}, err
	}
	cfg := Config{
		Addr:                          getenv("ALMANAUT_ADDR", DefaultAddr),
		DataDir:                       getenv("ALMANAUT_DATA_DIR", "./data"),
		DockerSocket:                  getenv("ALMANAUT_DOCKER_SOCKET", "/var/run/docker.sock"),
		NetworkScanEnabled:            getenvBool("ALMANAUT_ENABLE_NETWORK_SCAN", false),
		ScanSubnet:                    getenv("ALMANAUT_SCAN_SUBNET", ""),
		ProxmoxURL:                    getenv("ALMANAUT_PROXMOX_URL", ""),
		ProxmoxToken:                  proxmoxToken,
		XenOrchestraURL:               getenv("ALMANAUT_XO_URL", ""),
		XenOrchestraToken:             xenOrchestraToken,
		XenOrchestraInsecure:          getenvBool("ALMANAUT_XO_INSECURE", false),
		ProxmoxInsecure:               getenvBool("ALMANAUT_PROXMOX_INSECURE", false),
		AuthUser:                      getenv("ALMANAUT_AUTH_USER", ""),
		AuthPass:                      authPass,
		SecureCookies:                 getenvBool("ALMANAUT_SECURE_COOKIES", false),
		ResetAdmin:                    getenvBool("ALMANAUT_RESET_ADMIN", false),
		NtfyURL:                       getenv("ALMANAUT_NTFY_URL", ""),
		NtfyToken:                     ntfyToken,
		DiscordWebhookURL:             discordWebhookURL,
		AutomationControl:             getenvBool("ALMANAUT_AUTOMATION_CONTROL", false),
		AutomationAlertInterval:       getenvDuration("ALMANAUT_AUTOMATION_ALERT_INTERVAL", time.Minute),
		NotifyWithinDays:              getenvInt("ALMANAUT_NOTIFY_WITHIN_DAYS", 30),
		NotifyInterval:                getenvDuration("ALMANAUT_NOTIFY_INTERVAL", 24*time.Hour),
		WebhooksEnabled:               getenvBool("ALMANAUT_WEBHOOKS_ENABLED", false),
		WebhookTimeout:                getenvDuration("ALMANAUT_WEBHOOK_TIMEOUT", 10*time.Second),
		WebhookMaxAttempts:            getenvInt("ALMANAUT_WEBHOOK_MAX_ATTEMPTS", 5),
		KumaURL:                       getenv("ALMANAUT_KUMA_URL", ""),
		KumaUser:                      getenv("ALMANAUT_KUMA_USER", ""),
		KumaPass:                      kumaPass,
		KumaInsecure:                  getenvBool("ALMANAUT_KUMA_INSECURE", false),
		LivenessEnabled:               getenvBool("ALMANAUT_LIVENESS_ENABLED", false),
		LivenessInterval:              getenvDuration("ALMANAUT_LIVENESS_INTERVAL", 60*time.Second),
		LivenessTimeout:               getenvDuration("ALMANAUT_LIVENESS_TIMEOUT", 5*time.Second),
		CertProbeEnabled:              getenvBool("ALMANAUT_CERT_PROBE_ENABLED", false),
		CertProbeInterval:             getenvDuration("ALMANAUT_CERT_PROBE_INTERVAL", 24*time.Hour),
		CertProbeTimeout:              getenvDuration("ALMANAUT_CERT_PROBE_TIMEOUT", 10*time.Second),
		DiscoveryDockerInterval:       getenvDuration("ALMANAUT_DISCOVERY_DOCKER_INTERVAL", 0),
		DiscoveryNetworkInterval:      getenvDuration("ALMANAUT_DISCOVERY_NETWORK_INTERVAL", 0),
		DiscoveryXenOrchestraInterval: getenvDuration("ALMANAUT_DISCOVERY_XO_INTERVAL", 0),
		DiscoveryProxmoxInterval:      getenvDuration("ALMANAUT_DISCOVERY_PROXMOX_INTERVAL", 0),

		StaleAfterDays: getenvInt("ALMANAUT_STALE_AFTER_DAYS", 90),

		AuthAuditRetentionDays: getenvInt("ALMANAUT_AUTH_AUDIT_RETENTION_DAYS", 90),

		ProxyAuthHeader:        getenv("ALMANAUT_PROXY_AUTH_HEADER", ""),
		ProxyAuthAllowlist:     getenv("ALMANAUT_PROXY_AUTH_ALLOWLIST", ""),
		ProxyAuthAutoProvision: getenvBool("ALMANAUT_PROXY_AUTH_AUTOPROVISION", false),
		ProxyAuthDefaultRole:   getenv("ALMANAUT_PROXY_AUTH_DEFAULT_ROLE", "viewer"),
	}
	if err := loadBackupConfig(&cfg); err != nil {
		return Config{}, err
	}
	cfg.DiscoverySources, err = loadDiscoverySources(sourceFile, cfg)
	if err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// secretFromEnv resolves a secret from KEY, or from the file named by KEY_FILE
// when that is set (the "_FILE" convention used by Docker/Kubernetes secrets).
// Reading from a file keeps the secret out of the process environment, so it
// does not leak via `docker inspect`, /proc, or inherited child processes.
// KEY_FILE takes precedence over KEY. A single trailing newline (as left by
// `echo secret > file`) is stripped.
func secretFromEnv(key string) (string, error) {
	if path := os.Getenv(key + "_FILE"); path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("read %s_FILE: %w", key, err)
		}
		return strings.TrimRight(string(b), "\r\n"), nil
	}
	return os.Getenv(key), nil
}

// getenvBool reads a boolean env var. "1", "true", "yes" (any case) are true;
// anything else non-empty is false; unset returns def.
func getenvBool(key string, def bool) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	if v == "" {
		return def
	}
	return v == "1" || v == "true" || v == "yes"
}

// getenvInt reads a non-negative integer env var; unset, blank, unparseable, or
// negative values return def.
func getenvInt(key string, def int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return def
	}
	return n
}

// getenvDuration reads a Go duration env var (e.g. "24h", "30m"); unset, blank,
// unparseable, or non-positive values return def.
func getenvDuration(key string, def time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return def
	}
	return d
}
