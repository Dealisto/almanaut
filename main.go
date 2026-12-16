// Command almanaut is a lightweight, self-hosted homelab inventory and
// documentation server.
package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/Dealisto/almanaut/internal/backup"
	"github.com/Dealisto/almanaut/internal/certprobe"
	"github.com/Dealisto/almanaut/internal/config"
	"github.com/Dealisto/almanaut/internal/discovery"
	"github.com/Dealisto/almanaut/internal/job"
	"github.com/Dealisto/almanaut/internal/kuma"
	"github.com/Dealisto/almanaut/internal/liveness"
	"github.com/Dealisto/almanaut/internal/notify"
	"github.com/Dealisto/almanaut/internal/scheddiscovery"
	"github.com/Dealisto/almanaut/internal/snmp"
	"github.com/Dealisto/almanaut/internal/store"
	"github.com/Dealisto/almanaut/internal/web"
	"github.com/Dealisto/almanaut/internal/webhook"
)

// version is the build version, overridden at link time with
// -ldflags "-X main.version=...". It is surfaced at /version.
var version = "dev"

func databaseBackupJob(manager *backup.Manager, cfg config.Config) job.Definition {
	return job.Definition{
		Name:         "database-backup",
		Title:        "Database backup",
		Interval:     cfg.BackupInterval,
		Timeout:      cfg.BackupTimeout,
		StartupDelay: manager.StartupDelay,
		Run:          manager.Run,
	}
}

func main() {
	// Backup tools operate on explicit database paths. They must not load
	// server secrets, migrate data, bootstrap users, or start integrations.
	if len(os.Args) > 1 && (os.Args[1] == "backup" || os.Args[1] == "backup-verify") {
		os.Exit(runBackupCommand(os.Args[1:], os.Stdout, os.Stderr))
	}
	// "almanaut healthcheck" probes the local /healthz endpoint and exits 0/1.
	// It backs the container HEALTHCHECK, which cannot use a shell on the
	// distroless image, so the binary doubles as its own probe client.
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		// The running server already loaded its configuration. Missing or
		// rotated startup files must not make a healthy process fail its probe.
		addr := os.Getenv("ALMANAUT_ADDR")
		if addr == "" {
			addr = config.DefaultAddr
		}
		os.Exit(runHealthcheck(addr))
	}

	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("load config: %v", err)
	}

	snmpSources, err := config.LoadSNMPSources(os.Getenv("ALMANAUT_SNMP_SOURCES_FILE"))
	if err != nil {
		log.Fatalf("load SNMP sources: %v", err)
	}

	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		log.Fatalf("create data dir: %v", err)
	}
	dbPath := filepath.Join(cfg.DataDir, "almanaut.db")

	db, err := store.Open(dbPath)
	if err != nil {
		log.Fatalf("open database: %v", err)
	}
	defer db.Close()

	if err := store.Migrate(db, dbPath); err != nil {
		log.Fatalf("migrate database: %v", err)
	}

	if err := web.BootstrapAdmin(db, log.Default(), cfg.AuthUser, cfg.AuthPass, cfg.ResetAdmin); err != nil {
		log.Fatalf("bootstrap admin: %v", err)
	}

	var dispatcher webhook.Dispatcher = webhook.Noop{}
	var webhookQueue *webhook.DurableQueue // nil unless enabled; unfinished deliveries survive shutdown
	if cfg.WebhooksEnabled {
		webhookQueue = webhook.NewDurableQueue(db, webhook.Options{
			Timeout:     cfg.WebhookTimeout,
			MaxAttempts: cfg.WebhookMaxAttempts,
		})
		dispatcher = webhookQueue
		log.Println("outbound webhooks enabled")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Background loops that use the database. Shutdown waits for them before
	// the deferred db.Close, so a pass is not cut off between, say, sending a
	// notification and recording that it was sent.
	var background sync.WaitGroup

	// Uptime Kuma monitor sync: opt-in, enabled only when URL + user + pass
	// are all configured. The syncer receives the same post-commit events as
	// the webhook queue (fan-out) and also serves the admin Sync-now button.
	kumaOpts := web.KumaOptions{}
	kumaEnabled := cfg.KumaURL != "" && cfg.KumaUser != "" && cfg.KumaPass != ""
	if kumaEnabled {
		syncer := kuma.NewSyncer(
			kuma.NewClient(cfg.KumaURL, cfg.KumaUser, cfg.KumaPass, cfg.KumaInsecure),
			store.NewServiceRepo(db),
			store.NewKumaRepo(db),
			log.Default(),
		)
		background.Go(func() { syncer.Start(ctx) })
		dispatcher = webhook.Multi{dispatcher, syncer}
		kumaOpts = web.KumaOptions{Enabled: true, URL: cfg.KumaURL, Syncer: syncer}
		log.Println("uptime kuma sync enabled")
	}

	// Background jobs run through a shared runner (the Scheduled-tasks admin
	// page reflects it); it is always constructed so /tasks is always mounted
	// for admins, even before any job is registered below.
	runner := job.New(log.Default())
	runner.Register(job.Definition{
		Name: "private-script-cleanup", Title: "Private script database cleanup", Interval: time.Minute, MaxBackoff: time.Hour, Timeout: time.Hour,
		Run: func(ctx context.Context) error { return store.CleanupAutomationScripts(ctx, db) },
	})
	var databaseBackups *backup.Manager
	if cfg.BackupDir != "" {
		manager, err := backup.New(db, dbPath, cfg.BackupDir, cfg.BackupKeep, version)
		if err != nil {
			log.Fatalf("configure database backups: %v", err)
		}
		runner.Register(databaseBackupJob(manager, cfg))
		databaseBackups = manager
	}

	// The prober is always built so the manual "Probe now" button works even
	// when scheduled probing is disabled; only the background job below is
	// gated on cfg.CertProbeEnabled.
	certProbes := store.NewCertProbeRepo(db)
	prober := certprobe.New(store.NewCertificateRepo(db), certProbes, db, nil, cfg.CertProbeTimeout, nil, nil)

	// The scheduled-discovery run history is always available so
	// /discovery/runs is mounted even before any per-source job below runs.
	discoveryRuns := store.NewDiscoveryRunRepo(db)

	// Share configured clients between preview/import and scheduled discovery.
	webSources := make([]web.DiscoverySource, 0, len(cfg.DiscoverySources))
	scheduledSources := make([]scheddiscovery.Source, 0, len(cfg.DiscoverySources))
	for _, source := range cfg.DiscoverySources {
		ws := web.DiscoverySource{ID: source.ID, Name: source.Name, Kind: source.Kind}
		ss := scheddiscovery.Source{Key: source.Key(), Kind: source.Kind}
		switch source.Kind {
		case "docker", "podman":
			client := discovery.NewSocketClient(source.Socket)
			ws.Docker, ss.Docker = client, client
		case "proxmox":
			client := discovery.NewProxmoxClient(source.URL, source.Token, source.Insecure)
			ws.Proxmox, ss.Proxmox = client, client
		case "xen-orchestra":
			client := discovery.NewXenOrchestraClient(source.URL, source.Token, source.Insecure)
			ws.XenOrchestra, ss.XenOrchestra = client, client
		}
		webSources = append(webSources, ws)
		scheduledSources = append(scheduledSources, ss)
	}

	webSNMP := make([]web.SNMPSource, 0, len(snmpSources))
	for _, source := range snmpSources {
		collector, err := snmp.NewCollector(source)
		if err != nil {
			log.Fatalf("configure SNMP source %s: %v", source.ID, err)
		}
		manager := snmp.NewManager(db, source.ID, collector, source.Fingerprint())
		webSNMP = append(webSNMP, web.SNMPSource{ID: source.ID, Name: source.Name, OwnerType: source.OwnerType, OwnerID: source.OwnerID, Scanner: manager, Fingerprint: source.Fingerprint()})
		if source.Interval > 0 {
			runner.Register(job.Definition{Name: "snmp-" + source.ID, Title: "SNMP: " + source.Name, Interval: source.Interval, Timeout: snmp.ScanTimeout, Run: manager.Run})
		}
	}
	webConfig := web.Config{
		Hosts:                  store.NewHostRepo(db),
		Services:               store.NewServiceRepo(db),
		Networks:               store.NewNetworkRepo(db),
		Domains:                store.NewDomainRepo(db),
		Certificates:           store.NewCertificateRepo(db),
		Backups:                store.NewBackupRepo(db),
		Hardware:               store.NewHardwareRepo(db),
		Subscriptions:          store.NewSubscriptionRepo(db),
		Accounts:               store.NewAccountRepo(db),
		Sites:                  store.NewSiteRepo(db),
		Locations:              store.NewLocationRepo(db),
		Racks:                  store.NewRackRepo(db),
		Contacts:               store.NewContactRepo(db),
		Relationships:          store.NewRelationshipRepo(db),
		Tags:                   store.NewTagRepo(db),
		VLANs:                  store.NewVLANRepo(db),
		Reservations:           store.NewReservationRepo(db),
		Agents:                 store.NewAgentRepo(db),
		NICs:                   store.NewNICRepo(db),
		Ports:                  store.NewPortRepo(db),
		CertProber:             prober,
		CertProbes:             certProbes,
		DB:                     db,
		DiscoverySources:       webSources,
		SNMPSources:            webSNMP,
		NetScan:                discovery.NewNetworkScanner(),
		NetOpts:                web.NetDiscoveryOptions{Enabled: cfg.NetworkScanEnabled, DefaultSubnet: cfg.ScanSubnet},
		AutomationControl:      cfg.AutomationControl,
		AuthEnabled:            true,
		SecureCookies:          cfg.SecureCookies,
		Version:                version,
		Webhooks:               dispatcher,
		Kuma:                   kumaOpts,
		Tasks:                  runner,
		DiscoveryRuns:          discoveryRuns,
		StaleAfterDays:         cfg.StaleAfterDays,
		AuthAuditRetentionDays: cfg.AuthAuditRetentionDays,
		ProxyAuthHeader:        cfg.ProxyAuthHeader,
		ProxyAuthAllowlist:     cfg.ProxyAuthAllowlist,
		ProxyAuthAutoProvision: cfg.ProxyAuthAutoProvision,
		ProxyAuthDefaultRole:   cfg.ProxyAuthDefaultRole,
	}
	// Do not put a typed nil in the optional backup interface.
	if databaseBackups != nil {
		webConfig.DatabaseBackups = databaseBackups
	}
	if cfg.AutomationControl {
		runner.Register(job.Definition{
			Name: "automation-control-expiry", Title: "Expire automation control requests", Interval: time.Minute,
			Run: func(ctx context.Context) error { return store.ExpireAutomationControl(ctx, db) },
		})
	}
	handler := web.New(webConfig)
	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	// Run the server until a termination signal arrives, then shut it down
	// cleanly so in-flight requests finish (important under `docker stop`).
	serverErr := make(chan error, 1)
	go func() {
		log.Printf("Almanaut listening on %s (data: %s)", cfg.Addr, cfg.DataDir)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErr <- err
		}
	}()

	// Automation alerts track receipts per destination. Other notification jobs
	// share the same channel clients through the existing fan-out sender.
	var channels []notify.AutomationChannel
	var senders []notify.Sender
	addChannel := func(name, endpoint string, sender notify.Sender) {
		channels = append(channels, notify.NewAutomationChannel(name, endpoint, sender))
		senders = append(senders, sender)
	}
	if cfg.NtfyURL != "" {
		addChannel("ntfy", cfg.NtfyURL, notify.NewNtfyClient(cfg.NtfyURL, cfg.NtfyToken))
	}
	if cfg.DiscordWebhookURL != "" {
		addChannel("discord", cfg.DiscordWebhookURL, notify.NewDiscordClient(cfg.DiscordWebhookURL))
	}
	// Shared across every notification-emitting job; a no-op success when no
	// channel is configured, so it is always safe to build.
	sender := notify.NewMultiSender(senders...)
	// Register notification jobs when at least one destination is configured.
	if len(senders) > 0 {
		automationAlerts := notify.NewAutomationNotifier(db, channels)
		automationAlerts.ControlEnabled = cfg.AutomationControl
		runner.Register(job.Definition{
			Name:     "automation-alerts",
			Title:    "Automation alerts",
			Interval: cfg.AutomationAlertInterval,
			Run:      automationAlerts.Run,
		})
		notifier := notify.New(
			store.NewCertificateRepo(db),
			store.NewHardwareRepo(db),
			store.NewSubscriptionRepo(db),
			store.NewNotificationRepo(db),
			sender,
			cfg.NotifyWithinDays,
		)
		runner.Register(job.Definition{
			Name:     "expiry-notifications",
			Title:    "Expiry notifications",
			Interval: cfg.NotifyInterval,
			Timeout:  time.Minute,
			Run:      func(ctx context.Context) error { return notifier.Run(ctx, time.Now()) },
		})
	}

	// Liveness checks are opt-in: a background pass of TCP dials against
	// every host/service, recording up/down transitions and notifying via
	// the same sender fan-out as expiry notifications.
	if cfg.LivenessEnabled {
		checker := liveness.New(
			store.NewHostRepo(db),
			store.NewServiceRepo(db),
			store.NewLivenessRepo(db),
			sender,
			nil, // default TCP dialer
			cfg.LivenessTimeout,
			nil, // slog.Default
			nil, // time.Now
		)
		runner.Register(job.Definition{
			Name:     "liveness",
			Title:    "Liveness checks",
			Interval: cfg.LivenessInterval,
			Timeout:  cfg.LivenessInterval, // many slow dials may exceed the 1m default, even run concurrently
			Run:      checker.Run,
		})
		log.Println("liveness checks enabled")
	}

	// Scheduled certificate probing is opt-in; the prober itself is always
	// built above so the manual "Probe now" button works regardless.
	if cfg.CertProbeEnabled {
		runner.Register(job.Definition{
			Name:     "cert-probe",
			Title:    "Certificate probing",
			Interval: cfg.CertProbeInterval,
			Timeout:  cfg.CertProbeInterval,
			Run:      prober.Run,
		})
		log.Println("certificate probing enabled")
	}

	// Scheduled discovery is opt-in per source: each is gated by its own
	// interval plus that source's availability. Findings are only recorded
	// and notified here — nothing is auto-imported (see internal/scheddiscovery).
	for i, source := range cfg.DiscoverySources {
		if source.Interval <= 0 {
			continue
		}
		detector := scheddiscovery.NewSource(scheduledSources[i], store.NewServiceRepo(db), store.NewHostRepo(db), store.NewDiscoveryBindingRepo(db), discoveryRuns, sender, store.NewDiscoveryObservationRepo(db)).WithSnapshotRecorder(store.NewDiscoverySnapshotRepo(db))
		name := "discovery-" + source.Kind
		if source.ID != "default" {
			name += "-" + source.ID
		}
		runner.Register(job.Definition{Name: name, Title: "Discovery: " + source.Name, Interval: source.Interval, Timeout: source.Interval, Run: detector.Run})
		log.Printf("scheduled discovery enabled: %s", source.Key())
	}
	if cfg.DiscoveryNetworkInterval > 0 && cfg.NetworkScanEnabled && cfg.ScanSubnet != "" {
		detector := scheddiscovery.New(nil, discovery.NewNetworkScanner(), cfg.ScanSubnet, nil, store.NewServiceRepo(db), store.NewHostRepo(db), discoveryRuns, sender, nil, nil)
		runner.Register(job.Definition{Name: "discovery-network", Title: "Discovery: network", Interval: cfg.DiscoveryNetworkInterval, Timeout: cfg.DiscoveryNetworkInterval, Run: detector.RunNetwork})
		log.Println("scheduled network discovery enabled")
	}

	background.Go(func() { runner.Start(ctx) })

	select {
	case err := <-serverErr:
		log.Fatalf("server: %v", err)
	case <-ctx.Done():
		stop() // restore default signal handling so a second signal force-quits
		log.Println("shutting down...")
		// One deadline covers the whole shutdown, inside Docker's default 10s
		// stop grace period.
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 9*time.Second)
		if err := srv.Shutdown(shutdownCtx); err != nil {
			log.Printf("graceful shutdown failed: %v", err)
		}
		// ctx is cancelled, so every loop finishes its current pass and returns.
		if !waitUntil(shutdownCtx, background.Wait) {
			log.Println("background jobs still running at the shutdown deadline")
		}
		// Stop delivery workers before closing the database. Unfinished
		// requests and delayed retries stay in the outbox for the next startup.
		if webhookQueue != nil {
			if err := webhookQueue.Shutdown(shutdownCtx); err != nil {
				log.Println("webhook shutdown deadline reached; unfinished deliveries remain persisted")
			}
		}
		cancel()
		log.Println("stopped")
	}
}

// waitUntil runs wait in a goroutine and reports whether it returned before
// ctx ended.
func waitUntil(ctx context.Context, wait func()) bool {
	done := make(chan struct{})
	go func() {
		wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-ctx.Done():
		return false
	}
}

// runHealthcheck issues a GET to the local /healthz endpoint and returns a
// process exit code: 0 when it answers 200, 1 otherwise. addr is the server's
// listen address (e.g. ":8080" or "0.0.0.0:8080"). Wildcard listeners are
// probed through loopback; explicit hosts retain their address and IP family.
func runHealthcheck(addr string) int {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" {
		log.Printf("healthcheck: invalid address %q: %v", addr, err)
		return 1
	}
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	// URL.String escapes an IPv6 scope delimiter (%eth0 becomes %25eth0).
	// The listening address itself uses the unescaped network-address form.
	endpoint := (&url.URL{Scheme: "http", Host: net.JoinHostPort(host, port), Path: "/healthz"}).String()
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil // A local health probe must not go through an HTTP proxy.
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Timeout:   3 * time.Second,
		Transport: transport,
		// A login page or another endpoint answering 200 does not establish
		// that this process's health endpoint is healthy.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Get(endpoint)
	if err != nil {
		log.Printf("healthcheck: %v", err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		log.Printf("healthcheck: status %d", resp.StatusCode)
		return 1
	}
	return 0
}
