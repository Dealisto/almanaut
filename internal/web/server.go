// Package web wires HTTP routes and renders the server-side UI.
package web

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Dealisto/almanaut/internal/domain"
	"github.com/Dealisto/almanaut/internal/store"
	"github.com/Dealisto/almanaut/internal/webhook"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

// Config bundles everything New needs to build the HTTP handler. Using a struct
// instead of positional parameters prevents transposing same-typed repos.
type Config struct {
	Hosts         *store.HostRepo
	Services      *store.ServiceRepo
	Networks      *store.NetworkRepo
	Domains       *store.DomainRepo
	Certificates  *store.CertificateRepo
	Backups       *store.BackupRepo
	Hardware      *store.HardwareRepo
	Subscriptions *store.SubscriptionRepo
	Accounts      *store.AccountRepo
	Sites         *store.SiteRepo
	Locations     *store.LocationRepo
	Racks         *store.RackRepo
	Contacts      *store.ContactRepo
	Relationships *store.RelationshipRepo
	Tags          *store.TagRepo
	VLANs         *store.VLANRepo
	Reservations  *store.ReservationRepo
	// Agents backs the on-host agent's binding/report history for
	// POST /api/agent/report. Nil defaults to store.NewAgentRepo(DB) in New,
	// so every existing Config literal (which already sets DB) keeps working
	// unchanged.
	Agents *store.AgentRepo
	// NICs and Ports back the NIC / port inventory. Nil defaults to
	// store.NewNICRepo(DB) / store.NewPortRepo(DB) in New, so every existing
	// Config literal (which already sets DB) keeps working unchanged.
	NICs         *store.NICRepo
	Ports        *store.PortRepo
	DB           *sql.DB
	Logger       *log.Logger // nil → log.Default()
	Docker       dockerScanner
	NetScan      networkScanner
	NetOpts      NetDiscoveryOptions
	Proxmox      proxmoxScanner
	PVEOpts      ProxmoxOptions
	XenOrchestra xenOrchestraScanner
	XOOpts       XenOrchestraOptions
	// DiscoverySources replaces legacy engine configuration when non-nil.
	SNMPSources       []SNMPSource
	DiscoverySources  []DiscoverySource
	AutomationControl bool
	AuthEnabled       bool   // require login (main.go always sets this true; tests leave it false)
	SecureCookies     bool   // force the Secure flag on cookies (TLS-terminating proxy)
	Version           string // build version, surfaced at /version (defaults to "dev")
	// Webhooks receives entity-change events for outbound delivery. Nil defaults
	// to a no-op dispatcher (webhooks disabled).
	Webhooks webhook.Dispatcher
	// Kuma wires the Uptime Kuma sync admin page. Zero value = disabled.
	Kuma KumaOptions
	// Tasks exposes the background job runner to the Scheduled-tasks admin
	// page. Nil => the page and routes are not mounted.
	Tasks jobRunner
	// DatabaseBackups reads verified snapshot manifests from the configured
	// backup directory. Nil keeps the administration page in setup mode.
	DatabaseBackups databaseBackupLister
	// DiscoveryRuns backs the read-only discovery run-history admin page.
	// Nil => the page and route are not mounted.
	DiscoveryRuns *store.DiscoveryRunRepo
	// CertProber runs the "Probe now" TLS check from a certificate's detail
	// page (implemented by *certprobe.Prober).
	CertProber CertProber
	// CertProbes stores/reads each certificate's latest TLS probe result,
	// surfaced on the certificate detail page.
	CertProbes *store.CertProbeRepo
	// StaleAfterDays is the inventory-health staleness window: an entity with no
	// changelog activity (edit, discovery import, or acknowledgement) for longer
	// than this is reported as stale. 0 disables the rule.
	StaleAfterDays int
	// AuthAuditRetentionDays bounds how long authentication audit events are kept;
	// older events are pruned opportunistically. 0 disables pruning (keep forever).
	AuthAuditRetentionDays int
	// Reverse-proxy header authentication (SSO). ProxyAuthHeader empty disables it.
	// The header is trusted only from ProxyAuthAllowlist source addresses.
	ProxyAuthHeader        string
	ProxyAuthAllowlist     string // comma-separated IPs/CIDRs
	ProxyAuthAutoProvision bool
	ProxyAuthDefaultRole   string // role for auto-provisioned users (default "viewer")
}

// New builds the HTTP handler with all routes wired to the given repos.
func New(cfg Config) http.Handler {
	if cfg.Webhooks == nil {
		cfg.Webhooks = webhook.Noop{}
	}
	agents := cfg.Agents
	if agents == nil {
		agents = store.NewAgentRepo(cfg.DB)
	}
	nics := cfg.NICs
	if nics == nil {
		nics = store.NewNICRepo(cfg.DB)
	}
	software := store.NewSoftwareRepo(cfg.DB)
	automations := store.NewAutomationRepo(cfg.DB)
	interfaces := store.NewInterfaceRepo(cfg.DB)
	addresses := store.NewIPAddressRepo(cfg.DB)
	ports := cfg.Ports
	if ports == nil {
		ports = store.NewPortRepo(cfg.DB)
	}
	hosts, services, networks := cfg.Hosts, cfg.Services, cfg.Networks
	domains, certificates, backups := cfg.Domains, cfg.Certificates, cfg.Backups
	hardware, subscriptions, accounts := cfg.Hardware, cfg.Subscriptions, cfg.Accounts
	sites := cfg.Sites
	locations := cfg.Locations
	racks := cfg.Racks
	contacts := cfg.Contacts
	relationships, tags, db := cfg.Relationships, cfg.Tags, cfg.DB
	vlans := cfg.VLANs
	reservations := cfg.Reservations
	netscan, netOpts := cfg.NetScan, cfg.NetOpts
	discoverySources := configuredDiscoverySources(cfg)
	hostTypes := store.NewHostTypeRepo(db)
	hostRS := resource[domain.Host]{
		name: "hosts", sing: "host", title: "Hosts", heading: "Host",
		search: []string{"e.name", "e.type", "COALESCE((SELECT label FROM host_types WHERE name=e.type), e.type)", "e.os", "e.cpu", "e.ram", "e.disk", "e.status", "e.notes", "(SELECT group_concat(value, ' ') FROM json_each(e.ips))"},
		query: inventoryQuery("hosts", "e.name", "e.name",
			sqlField("Type", "COALESCE((SELECT label FROM host_types WHERE name=e.type), e.type)"),
			sqlField("OS", "e.os"),
			sqlField("CPU", "e.cpu"),
			sqlField("RAM", "e.ram"),
			sqlField("Disk", "e.disk"),
			sqlField("Status", "e.status"),
			sqlField("IPs", "(SELECT group_concat(value, ', ') FROM json_each(e.ips))"),
			sqlField("Rack", sqlReference("racks", "rack_id", "r.name")),
			sqlField("Rack position (U)", sqlRackPosition()),
			sqlField("Liveness", sqlLiveness("host")),
		),
		repo:         hosts,
		parse:        parseHost,
		restoreDraft: restoreHostProtectionDraft,
		label:        func(h domain.Host) string { return h.Name },
		id:           func(h domain.Host) int64 { return h.ID },
		setID:        func(h *domain.Host, id int64) { h.ID = id },
		notes:        func(h domain.Host) string { return h.Notes },
		fields: func(h domain.Host) []fieldRow {
			return []fieldRow{
				{"Type", h.TypeLabel}, {"OS", h.OS}, {"CPU", h.CPU}, {"RAM", h.RAM},
				{"Disk", h.Disk}, {"Status", h.Status}, {"IPs", strings.Join(h.IPs, ", ")},
				{"Rack", rackLabel(racks, h.RackID)}, {"Rack position (U)", rackPosLabel(h.RackID, h.RackPosition, h.UHeight)},
				{"Liveness", livenessLabel(h.Liveness)},
			}
		},
		children: func(h domain.Host, cat entityCatalog) (*childrenSection, error) {
			return ownedNetworkChildren(ports, interfaces, "host", h.ID, cat)
		},
		agent:    agentSectionFor(agents, hosts),
		newItem:  domain.Host{Type: "physical", UHeight: 1},
		listTmpl: "hosts.html", formTmpl: "host_form.html",
		loadExtras: func() (map[string]any, error) {
			types, err := hostTypes.List()
			if err != nil {
				return nil, err
			}
			rackList, err := racks.List()
			if err != nil {
				return nil, err
			}
			return map[string]any{"Types": types, "Racks": rackList}, nil
		},
	}
	nicRS := resource[domain.NIC]{
		name: "nics", sing: "nic", title: "NICs", heading: "NIC",
		search: []string{"e.name", "e.kind", "e.model", "e.serial", sqlNICHost(), "e.notes"},
		query: inventoryQuery("nics", sqlOwnedLabel(sqlNICHost()), "e.host_id,e.name",
			sqlField("Host", sqlNICHost()),
			sqlField("Kind", "e.kind"),
			sqlField("Model", "e.model"),
			sqlField("Serial", "e.serial"),
		),
		repo:  nics,
		parse: parseNIC,
		label: func(n domain.NIC) string {
			if n.HostName == "" {
				return n.Name
			}
			return n.HostName + " / " + n.Name
		},
		id:    func(n domain.NIC) int64 { return n.ID },
		setID: func(n *domain.NIC, id int64) { n.ID = id },
		notes: func(n domain.NIC) string { return n.Notes },
		fields: func(n domain.NIC) []fieldRow {
			return []fieldRow{
				{"Host", n.HostName},
				{"Kind", n.Kind},
				{"Model", n.Model},
				{"Serial", n.Serial},
			}
		},
		children: func(n domain.NIC, cat entityCatalog) (*childrenSection, error) {
			list, err := ports.List()
			if err != nil {
				return nil, err
			}
			items := []childRef{}
			for _, p := range list {
				if p.NICID == n.ID {
					items = append(items, childRef{Label: portChildLabel(p), Path: cat.path("port", p.ID), Connected: p.PeerPortID != 0})
				}
			}
			return &childrenSection{Title: "Ports", Items: items}, nil
		},
		loadExtras: func() (map[string]any, error) {
			hostList, err := hosts.List()
			if err != nil {
				return nil, err
			}
			return map[string]any{"Kinds": domain.NICKinds, "Hosts": hostList}, nil
		},
		newItem:  domain.NIC{Kind: "onboard"},
		listTmpl: "nics.html", formTmpl: "nic_form.html",
	}
	portRS := resource[domain.Port]{
		name: "ports", sing: "port", title: "Ports", heading: "Port",
		search: []string{"e.name", "e.mac", sqlOwner("e"), sqlNICName(), "e.notes"},
		query: inventoryQuery("ports", sqlOwnedLabel(sqlOwner("e")), "e.owner_type,e.owner_id,LENGTH(e.name),e.name",
			sqlField("Owner", sqlOwner("e")),
			sqlField("NIC", "COALESCE(NULLIF(("+sqlNICName()+"),''),'—')"),
			sqlField("MAC", "e.mac"),
			sqlField("Management only", "CASE WHEN e.mgmt_only THEN 'yes' ELSE 'no' END"),
			sqlField("Connected to", sqlPortPeer()),
		),
		repo:  ports,
		parse: parsePort,
		label: func(p domain.Port) string {
			if p.OwnerName == "" {
				return p.Name
			}
			return p.OwnerName + " / " + p.Name
		},
		id:    func(p domain.Port) int64 { return p.ID },
		setID: func(p *domain.Port, id int64) { p.ID = id },
		notes: func(p domain.Port) string { return p.Notes },
		fields: func(p domain.Port) []fieldRow {
			mgmt := "no"
			if p.MgmtOnly {
				mgmt = "yes"
			}
			nic := p.NICName
			if nic == "" {
				nic = "—"
			}
			peer := p.PeerLabel
			if peer == "" {
				peer = "—"
			}
			return []fieldRow{
				{"Owner", p.OwnerName},
				{"NIC", nic},
				{"MAC", p.MAC},
				{"Management only", mgmt},
				{"Connected to", peer},
			}
		},
		// fieldRow values are plain text, so the owner / NIC / peer links live
		// in this children section instead.
		children: func(p domain.Port, cat entityCatalog) (*childrenSection, error) {
			items := []childRef{{Label: "Owner: " + p.OwnerName, Path: cat.path(p.OwnerType, p.OwnerID)}}
			if p.NICID != 0 {
				items = append(items, childRef{Label: "NIC: " + p.NICName, Path: cat.path("nic", p.NICID)})
			}
			if p.PeerPortID != 0 {
				items = append(items, childRef{Label: "Connected to: " + p.PeerLabel, Path: cat.path("port", p.PeerPortID)})
			}
			return &childrenSection{Title: "Connections", Items: items}, nil
		},
		loadExtras: func() (map[string]any, error) {
			nicList, err := nics.List()
			if err != nil {
				return nil, err
			}
			portList, err := ports.List()
			if err != nil {
				return nil, err
			}
			owners, err := ownerOptions(hosts, hardware)
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"Owners": owners,
				"NICs":   nicList,
				"Ports":  portList,
			}, nil
		},
		newItem:  domain.Port{OwnerType: "hardware"},
		listTmpl: "ports.html", formTmpl: "port_form.html",
	}
	controlEnabled := cfg.AutomationControl && cfg.AuthEnabled
	automationRS := automationResource(automations, hosts, controlEnabled)
	hostRS.captureEffects = hostAutomationEffects(automations, automationRS)
	portRS.captureEffects = portConnectionEffects(ports, portRS)
	nicRS.captureEffects = nicPortEffects(ports, portRS)
	const softwareLabel = "CASE WHEN e.version='' THEN e.name ELSE e.name||' '||e.version END"
	resources := []mountable{
		hostRS,
		resource[domain.Service]{
			name: "services", sing: "service", title: "Services", heading: "Service",
			search: []string{"e.name", "e.kind", "e.url", "e.ports", "e.category", "e.notes"},
			query: inventoryQuery("services", "e.name", "e.name",
				sqlField("Kind", "e.kind"),
				sqlField("URL", "e.url"),
				sqlField("Ports", "e.ports"),
				sqlField("Category", "e.category"),
				sqlField("Liveness", sqlLiveness("service")),
			),
			repo:  services,
			parse: parseService,
			label: func(s domain.Service) string { return s.Name },
			id:    func(s domain.Service) int64 { return s.ID },
			setID: func(s *domain.Service, id int64) { s.ID = id },
			notes: func(s domain.Service) string { return s.Notes },
			fields: func(s domain.Service) []fieldRow {
				return []fieldRow{
					{"Kind", s.Kind},
					{"URL", s.URL},
					{"Ports", s.Ports},
					{"Category", s.Category},
					{"Liveness", livenessLabel(s.Liveness)},
				}
			},
			newItem:  domain.Service{Kind: "container"},
			listTmpl: "services.html", formTmpl: "service_form.html",
			extras: func() map[string]any { return map[string]any{"Kinds": domain.ServiceKinds} },
		},
		resource[domain.Software]{
			name: "software", sing: "software", title: "Software", heading: "Software",
			search: []string{softwareLabel, "e.subtype", "e.notes"},
			query: store.InventoryQuery{
				Table: "software", Label: softwareLabel, Order: "e.name",
				Fields: []store.InventoryField{
					sqlField("Name", "e.name"),
					sqlField("Version", "e.version"),
					sqlField("Subtype", "e.subtype"),
				},
			},
			repo:  software,
			parse: parseSoftware,
			label: domain.Software.Label,
			id:    func(s domain.Software) int64 { return s.ID },
			setID: func(s *domain.Software, id int64) { s.ID = id },
			notes: func(s domain.Software) string { return s.Notes },
			fields: func(s domain.Software) []fieldRow {
				return []fieldRow{{"Version", s.Version}, {"Subtype", s.Subtype}}
			},
			newItem:       domain.Software{},
			formOptions:   softwareFormExtras,
			saveFormLinks: saveSoftwareLinks,
			listUsage:     softwareUsage(software),
			listTmpl:      "software.html", formTmpl: "software_form.html",
		},
		resource[domain.Network]{
			name: "networks", sing: "network", title: "Networks", heading: "Network",
			search: []string{"e.name", "e.cidr", "e.gateway", "e.notes"},
			query: inventoryQuery("networks", "e.name", "e.name",
				sqlField("CIDR", "e.cidr"),
				sqlField("VLAN", sqlReference("vlans", "vlan_id", "'VLAN '||r.vid||' ('||r.name||')'")),
				sqlField("Gateway", "e.gateway"),
			),
			repo:  networks,
			parse: parseNetwork,
			label: func(n domain.Network) string { return n.Name },
			id:    func(n domain.Network) int64 { return n.ID },
			setID: func(n *domain.Network, id int64) { n.ID = id },
			notes: func(n domain.Network) string { return n.Notes },
			fields: func(n domain.Network) []fieldRow {
				return []fieldRow{
					{"CIDR", n.CIDR},
					{"VLAN", vlanLabel(vlans, n.VLANID)},
					{"Gateway", n.Gateway},
				}
			},
			loadExtras: func() (map[string]any, error) {
				list, err := vlans.List()
				if err != nil {
					return nil, err
				}
				return map[string]any{"VLANs": list}, nil
			},
			newItem:  domain.Network{},
			listTmpl: "networks.html", formTmpl: "network_form.html",
			ipam: func(n domain.Network) *ipamSection {
				nets, err := networks.List()
				if err != nil {
					return nil
				}
				resList, err := reservations.List()
				if err != nil {
					return nil
				}
				hostList, err := store.IPAMHosts(db)
				if err != nil {
					return nil
				}
				if u, ok := domain.BuildNetworkUsage(n.ID, nets, hostList, resList); ok {
					s := buildIPAMSection(u)
					for _, o := range domain.NetworkOverlaps(n, nets) {
						// Network route base is regular, so build the path directly
						// (the entity catalog is not yet in scope in this closure).
						s.Overlaps = append(s.Overlaps, overlapView{
							Name: o.Name, CIDR: o.CIDR, URL: fmt.Sprintf("/networks/%d", o.ID),
						})
					}
					return &s
				}
				return nil
			},
		},
		resource[domain.Domain]{
			name: "domains", sing: "domain", title: "Domains", heading: "Domain",
			search: []string{"e.fqdn", "e.provider", "e.notes"},
			query: inventoryQuery("domains", "e.fqdn", "e.fqdn",
				sqlField("Provider", "e.provider"),
			),
			repo:  domains,
			parse: parseDomain,
			label: func(d domain.Domain) string { return d.FQDN },
			id:    func(d domain.Domain) int64 { return d.ID },
			setID: func(d *domain.Domain, id int64) { d.ID = id },
			notes: func(d domain.Domain) string { return d.Notes },
			fields: func(d domain.Domain) []fieldRow {
				return []fieldRow{
					{"Provider", d.Provider},
				}
			},
			newItem:  domain.Domain{},
			listTmpl: "domains.html", formTmpl: "domain_form.html",
		},
		resource[domain.Certificate]{
			name: "certificates", sing: "certificate", title: "Certificates", heading: "Certificate",
			search: []string{"e.subject", "e.issuer", "e.notes"},
			query: inventoryQuery("certificates", "e.subject", "e.expires_on",
				sqlField("Issuer", "e.issuer"),
				sqlField("Expires on", "e.expires_on"),
				sqlField("Auto-renew", "CASE WHEN e.auto_renew THEN 'yes' ELSE 'no' END"),
				sqlField("Probe target", "e.probe_target"),
			),
			repo:  certificates,
			parse: parseCertificate,
			label: func(c domain.Certificate) string { return c.Subject },
			id:    func(c domain.Certificate) int64 { return c.ID },
			setID: func(c *domain.Certificate, id int64) { c.ID = id },
			notes: func(c domain.Certificate) string { return c.Notes },
			fields: func(c domain.Certificate) []fieldRow {
				autoRenew := "no"
				if c.AutoRenew {
					autoRenew = "yes"
				}
				return []fieldRow{
					{"Issuer", c.Issuer},
					{"Expires on", c.ExpiresOn},
					{"Auto-renew", autoRenew},
					{"Probe target", c.ProbeTarget},
				}
			},
			probe:    certProbeSection(cfg.CertProbes),
			newItem:  domain.Certificate{},
			listTmpl: "certificates.html", formTmpl: "certificate_form.html",
		},
		resource[domain.Backup]{
			name: "backups", sing: "backup", title: "Backups", heading: "Backup",
			search: []string{"e.source", "e.destination", "e.frequency", "e.last_run", "e.notes"},
			query: inventoryQuery("backups", "e.source", "e.source",
				sqlField("Destination", "e.destination"),
				sqlField("Frequency", "e.frequency"),
				sqlField("Last run", "e.last_run"),
			),
			repo:         backups,
			parse:        parseBackup,
			restoreDraft: restoreBackupPolicyDraft,
			children:     backupRunsChildren,
			label:        func(b domain.Backup) string { return b.Source },
			id:           func(b domain.Backup) int64 { return b.ID },
			setID:        func(b *domain.Backup, id int64) { b.ID = id },
			notes:        func(b domain.Backup) string { return b.Notes },
			fields: func(b domain.Backup) []fieldRow {
				return []fieldRow{
					{"Destination", b.Destination},
					{"Frequency", b.Frequency},
					{"Last run", b.LastRun},
				}
			},
			newItem:  domain.Backup{},
			listTmpl: "backups.html", formTmpl: "backup_form.html",
		},
		automationRS,
		resource[domain.Hardware]{
			name: "hardware", sing: "hardware", title: "Hardware", heading: "Hardware",
			search: []string{"e.name", "e.kind", "e.manufacturer", "e.model", "e.serial", "e.location", "e.status", "e.notes"},
			query: inventoryQuery("hardware", "e.name", "e.name",
				sqlField("Kind", "e.kind"),
				sqlField("Manufacturer", "e.manufacturer"),
				sqlField("Model", "e.model"),
				sqlField("Serial", "e.serial"),
				sqlField("Location", "e.location"),
				sqlField("Purchase date", "e.purchase_date"),
				sqlField("Warranty end", "e.warranty_end"),
				sqlField("Status", "e.status"),
				sqlField("Rack", sqlReference("racks", "rack_id", "r.name")),
				sqlField("Rack position (U)", sqlRackPosition()),
			),
			repo:  hardware,
			parse: parseHardware,
			label: func(h domain.Hardware) string { return h.Name },
			id:    func(h domain.Hardware) int64 { return h.ID },
			setID: func(h *domain.Hardware, id int64) { h.ID = id },
			notes: func(h domain.Hardware) string { return h.Notes },
			fields: func(h domain.Hardware) []fieldRow {
				return []fieldRow{
					{"Kind", h.Kind},
					{"Manufacturer", h.Manufacturer},
					{"Model", h.Model},
					{"Serial", h.Serial},
					{"Location", h.Location},
					{"Purchase date", h.PurchaseDate},
					{"Warranty end", h.WarrantyEnd},
					{"Status", h.Status},
					{"Rack", rackLabel(racks, h.RackID)},
					{"Rack position (U)", rackPosLabel(h.RackID, h.RackPosition, h.UHeight)},
				}
			},
			children: func(h domain.Hardware, cat entityCatalog) (*childrenSection, error) {
				return ownedNetworkChildren(ports, interfaces, "hardware", h.ID, cat)
			},
			loadExtras: func() (map[string]any, error) {
				rackList, err := racks.List()
				if err != nil {
					return nil, err
				}
				return map[string]any{"Racks": rackList}, nil
			},
			newItem:  domain.Hardware{UHeight: 1},
			listTmpl: "hardware.html", formTmpl: "hardware_form.html",
		},
		resource[domain.Subscription]{
			name: "subscriptions", sing: "subscription", title: "Subscriptions", heading: "Subscription",
			search: []string{"e.name", "e.kind", "e.provider", "e.currency", "e.billing_cycle", "e.status", "e.notes"},
			query: inventoryQuery("subscriptions", "e.name", "e.name",
				sqlField("Kind", "e.kind"),
				sqlField("Provider", "e.provider"),
				sqlField("Amount", "CASE WHEN e.amount<>'' AND e.currency<>'' THEN e.amount||' '||e.currency ELSE e.amount END"),
				sqlField("Billing cycle", "e.billing_cycle"),
				sqlField("Renewal date", "e.renewal_date"),
				sqlField("Auto-renew", "CASE WHEN e.auto_renew THEN 'yes' ELSE 'no' END"),
				sqlField("Status", "e.status"),
			),
			repo:  subscriptions,
			parse: parseSubscription,
			label: func(s domain.Subscription) string { return s.Name },
			id:    func(s domain.Subscription) int64 { return s.ID },
			setID: func(s *domain.Subscription, id int64) { s.ID = id },
			notes: func(s domain.Subscription) string { return s.Notes },
			fields: func(s domain.Subscription) []fieldRow {
				price := s.Amount
				if s.Amount != "" && s.Currency != "" {
					price = s.Amount + " " + s.Currency
				}
				autoRenew := "no"
				if s.AutoRenew {
					autoRenew = "yes"
				}
				return []fieldRow{
					{"Kind", s.Kind},
					{"Provider", s.Provider},
					{"Amount", price},
					{"Billing cycle", s.BillingCycle},
					{"Renewal date", s.RenewalDate},
					{"Auto-renew", autoRenew},
					{"Status", s.Status},
				}
			},
			newItem:  domain.Subscription{},
			listTmpl: "subscriptions.html", formTmpl: "subscription_form.html",
		},
		resource[domain.Account]{
			name: "accounts", sing: "account", title: "Accounts", heading: "Account",
			search: []string{"e.name", "e.kind", "e.username", "e.password_manager", "e.secret_ref", "e.url", "e.status", "e.notes"},
			query: inventoryQuery("accounts", "e.name", "e.name",
				sqlField("Kind", "e.kind"),
				sqlField("Username", "e.username"),
				sqlField("Password manager", "e.password_manager"),
				sqlField("Secret ref", "e.secret_ref"),
				sqlField("URL", "e.url"),
				sqlField("Status", "e.status"),
			),
			repo:  accounts,
			parse: parseAccount,
			label: func(a domain.Account) string { return a.Name },
			id:    func(a domain.Account) int64 { return a.ID },
			setID: func(a *domain.Account, id int64) { a.ID = id },
			notes: func(a domain.Account) string { return a.Notes },
			fields: func(a domain.Account) []fieldRow {
				return []fieldRow{
					{"Kind", a.Kind},
					{"Username", a.Username},
					{"Password manager", a.PasswordManager},
					{"Secret ref", a.SecretRef},
					{"URL", a.URL},
					{"Status", a.Status},
				}
			},
			newItem:  domain.Account{},
			listTmpl: "accounts.html", formTmpl: "account_form.html",
		},
		resource[domain.Site]{
			name: "sites", sing: "site", title: "Sites", heading: "Site",
			search: []string{"e.name", "e.address", "e.notes"},
			query: inventoryQuery("sites", "e.name", "e.name",
				sqlField("Address", "e.address"),
			),
			repo:  sites,
			parse: parseSite,
			label: func(s domain.Site) string { return s.Name },
			id:    func(s domain.Site) int64 { return s.ID },
			setID: func(s *domain.Site, id int64) { s.ID = id },
			notes: func(s domain.Site) string { return s.Notes },
			fields: func(s domain.Site) []fieldRow {
				return []fieldRow{{"Address", s.Address}}
			},
			children: func(s domain.Site, cat entityCatalog) (*childrenSection, error) {
				locs, err := locations.List()
				if err != nil {
					return nil, err
				}
				items := []childRef{}
				for _, l := range locs {
					if l.SiteID == s.ID {
						items = append(items, childRef{Label: l.Name, Path: cat.path("location", l.ID)})
					}
				}
				return &childrenSection{Title: "Locations", Items: items}, nil
			},
			newItem:  domain.Site{},
			listTmpl: "sites.html", formTmpl: "site_form.html",
		},
		resource[domain.Location]{
			name: "locations", sing: "location", title: "Locations", heading: "Location",
			search: []string{"e.name", "e.notes"},
			query: inventoryQuery("locations", "e.name", "e.name",
				sqlField("Site", sqlReference("sites", "site_id", "r.name")),
			),
			repo:  locations,
			parse: parseLocation,
			label: func(l domain.Location) string { return l.Name },
			id:    func(l domain.Location) int64 { return l.ID },
			setID: func(l *domain.Location, id int64) { l.ID = id },
			notes: func(l domain.Location) string { return l.Notes },
			fields: func(l domain.Location) []fieldRow {
				return []fieldRow{{"Site", siteLabel(sites, l.SiteID)}}
			},
			children: func(l domain.Location, cat entityCatalog) (*childrenSection, error) {
				rk, err := racks.List()
				if err != nil {
					return nil, err
				}
				items := []childRef{}
				for _, k := range rk {
					if k.LocationID == l.ID {
						items = append(items, childRef{Label: k.Name, Path: cat.path("rack", k.ID)})
					}
				}
				return &childrenSection{Title: "Racks", Items: items}, nil
			},
			loadExtras: func() (map[string]any, error) {
				list, err := sites.List()
				if err != nil {
					return nil, err
				}
				return map[string]any{"Sites": list}, nil
			},
			newItem:  domain.Location{},
			listTmpl: "locations.html", formTmpl: "location_form.html",
		},
		resource[domain.Rack]{
			name: "racks", sing: "rack", title: "Racks", heading: "Rack",
			search: []string{"e.name", "e.notes"},
			query: inventoryQuery("racks", "e.name", "e.name",
				sqlField("Location", sqlReference("locations", "location_id", "r.name")),
				sqlField("Height (U)", "e.u_height"),
			),
			repo:  racks,
			parse: parseRack,
			label: func(k domain.Rack) string { return k.Name },
			id:    func(k domain.Rack) int64 { return k.ID },
			setID: func(k *domain.Rack, id int64) { k.ID = id },
			notes: func(k domain.Rack) string { return k.Notes },
			fields: func(k domain.Rack) []fieldRow {
				return []fieldRow{
					{"Location", locationLabel(locations, k.LocationID)},
					{"Height (U)", strconv.Itoa(k.UHeight)},
				}
			},
			loadExtras: func() (map[string]any, error) {
				list, err := locations.List()
				if err != nil {
					return nil, err
				}
				return map[string]any{"Locations": list}, nil
			},
			elevation: func(k domain.Rack, cat entityCatalog) (*elevationSection, error) {
				hs, err := hosts.List()
				if err != nil {
					return nil, err
				}
				hw, err := hardware.List()
				if err != nil {
					return nil, err
				}
				return buildElevationSection(k, hs, hw, cat), nil
			},
			newItem:  domain.Rack{UHeight: 42},
			listTmpl: "racks.html", formTmpl: "rack_form.html",
		},
		resource[domain.Contact]{
			name: "contacts", sing: "contact", title: "Contacts", heading: "Contact",
			search: []string{"e.name", "e.email", "e.phone", "e.role", "e.organization", "e.notes"},
			query: inventoryQuery("contacts", "e.name", "e.name",
				sqlField("Email", "e.email"),
				sqlField("Phone", "e.phone"),
				sqlField("Role", "e.role"),
				sqlField("Organization", "e.organization"),
			),
			repo:  contacts,
			parse: parseContact,
			label: func(c domain.Contact) string { return c.Name },
			id:    func(c domain.Contact) int64 { return c.ID },
			setID: func(c *domain.Contact, id int64) { c.ID = id },
			notes: func(c domain.Contact) string { return c.Notes },
			fields: func(c domain.Contact) []fieldRow {
				return []fieldRow{
					{"Email", c.Email},
					{"Phone", c.Phone},
					{"Role", c.Role},
					{"Organization", c.Organization},
				}
			},
			newItem:  domain.Contact{},
			listTmpl: "contacts.html", formTmpl: "contact_form.html",
		},
		resource[domain.VLAN]{
			name: "vlans", sing: "vlan", title: "VLANs", heading: "VLAN",
			search: []string{"e.name", "e.vid", "e.notes"},
			query: inventoryQuery("vlans", "e.name", "e.vid",
				sqlField("VLAN ID", "e.vid"),
			),
			repo:  vlans,
			parse: parseVLAN,
			label: func(v domain.VLAN) string { return v.Name },
			id:    func(v domain.VLAN) int64 { return v.ID },
			setID: func(v *domain.VLAN, id int64) { v.ID = id },
			notes: func(v domain.VLAN) string { return v.Notes },
			fields: func(v domain.VLAN) []fieldRow {
				return []fieldRow{{"VLAN ID", strconv.Itoa(v.VID)}}
			},
			newItem:  domain.VLAN{},
			listTmpl: "vlans.html", formTmpl: "vlan_form.html",
		},
		resource[domain.Reservation]{
			name: "reservations", sing: "reservation", title: "Reservations", heading: "Reservation",
			search: []string{"e.name", "e.start_ip", "e.end_ip", "e.notes"},
			query: inventoryQuery("ip_reservations", "e.name", "e.name",
				sqlField("Network", sqlReference("networks", "network_id", "r.name")),
				sqlField("Start IP", "e.start_ip"),
				sqlField("End IP", "e.end_ip"),
			),
			repo:  reservations,
			parse: parseReservation,
			label: func(v domain.Reservation) string { return v.Name },
			id:    func(v domain.Reservation) int64 { return v.ID },
			setID: func(v *domain.Reservation, id int64) { v.ID = id },
			notes: func(v domain.Reservation) string { return v.Notes },
			fields: func(v domain.Reservation) []fieldRow {
				return []fieldRow{
					{"Network", reservationNetworkLabel(networks, v.NetworkID)},
					{"Start IP", v.StartIP},
					{"End IP", v.EndIP},
				}
			},
			loadExtras: func() (map[string]any, error) {
				list, err := networks.List()
				if err != nil {
					return nil, err
				}
				return map[string]any{"Networks": list}, nil
			},
			newItem:  domain.Reservation{},
			listTmpl: "reservations.html", formTmpl: "reservation_form.html",
		},

		resource[domain.NetworkInterface]{
			name: "interfaces", sing: "interface", title: "Interfaces", heading: "Interface",
			search: []string{"e.name", "e.kind", "e.mac", "e.notes"},
			query:  inventoryQuery("network_interfaces", "e.owner_type || ':' || e.owner_id || ' / ' || e.name", "e.owner_type, e.owner_id, e.name", sqlField("Kind", "e.kind"), sqlField("Owner type", "e.owner_type"), sqlField("Owner ID", "e.owner_id"), sqlField("MAC", "e.mac"), sqlField("MTU", "e.mtu"), sqlField("Enabled", "e.enabled")),
			repo:   interfaces, parse: parseInterface, label: networkInterfaceLabel,
			id: func(v domain.NetworkInterface) int64 { return v.ID }, setID: func(v *domain.NetworkInterface, id int64) { v.ID = id }, notes: func(v domain.NetworkInterface) string { return v.Notes },
			fields: func(v domain.NetworkInterface) []fieldRow {
				return []fieldRow{{"Owner", fmt.Sprintf("%s:%d", v.OwnerType, v.OwnerID)}, {"Kind", v.Kind}, {"MAC", v.MAC}, {"MTU", strconv.Itoa(v.MTU)}, {"Enabled", strconv.FormatBool(v.Enabled)}}
			},
			children: interfaceChildren(addresses), loadExtras: interfaceExtras(hosts, hardware, ports, vlans),
			newItem: domain.NetworkInterface{OwnerType: "host", Kind: "physical", Enabled: true}, listTmpl: "interfaces.html", formTmpl: "interface_form.html",
		},
		resource[domain.IPAddress]{
			name: "ip-addresses", sing: "ipaddress", title: "IP addresses", heading: "IP address",
			search: []string{"e.address", "e.dns_name", "e.status", "e.notes"},
			query:  inventoryQuery("ip_addresses", "e.address", "e.address", sqlField("Status", "e.status"), sqlField("DNS name", "e.dns_name"), sqlField("Interface", sqlReference("network_interfaces", "interface_id", "r.owner_type || ':' || r.owner_id || ' / ' || r.name"))),
			repo:   addresses, parse: parseIPAddress, label: func(v domain.IPAddress) string { return v.Address },
			id: func(v domain.IPAddress) int64 { return v.ID }, setID: func(v *domain.IPAddress, id int64) { v.ID = id }, notes: func(v domain.IPAddress) string { return v.Notes },
			fields: func(v domain.IPAddress) []fieldRow {
				return []fieldRow{{"Address", v.Address}, {"Status", v.Status}, {"DNS name", v.DNSName}}
			},
			children: func(v domain.IPAddress, cat entityCatalog) (*childrenSection, error) {
				items := []childRef{}
				if v.InterfaceID != 0 {
					items = append(items, childRef{Label: "Assigned interface", Path: cat.path("interface", v.InterfaceID)})
				}
				return &childrenSection{Title: "Assignment", Items: items}, nil
			},
			loadExtras: func() (map[string]any, error) {
				list, err := interfaces.List()
				return map[string]any{"Interfaces": list, "Statuses": domain.IPAddressStatuses}, err
			},
			newItem: domain.IPAddress{Status: "active"}, listTmpl: "ip_addresses.html", formTmpl: "ip_address_form.html",
		},
		nicRS,
		portRS,
	}
	changelog := store.NewChangelogRepo(db)
	journal := store.NewJournalRepo(db)
	users := store.NewUserRepo(db)
	sessions := store.NewSessionRepo(db)
	tokens := store.NewTokenRepo(db)
	customFields := store.NewCustomFieldRepo(db)
	attachments := store.NewAttachmentRepo(db)
	webhooks := store.NewWebhookRepo(db)
	webhookOutbox := store.NewWebhookOutboxRepo(db)
	savedViews := store.NewSavedViewRepo(db)
	authEvents := store.NewAuthEventRepo(db)
	totp := store.NewTOTPRepo(db)
	tokenUses := newTokenUseLog()
	ssoLog := newTokenUseLog()
	cat := entityCatalog{db: db, resources: resources}
	previews := newCSVPreviewStore()
	deps := handlerDeps{cat: cat, tags: tags, rels: relationships, changelog: changelog, journal: journal, customFields: customFields, attachments: attachments, db: db, webhooks: cfg.Webhooks}
	r := chi.NewRouter()
	logger := cfg.Logger
	if logger == nil {
		logger = log.Default()
	}
	r.Use(middleware.RequestID)
	r.Use(requestLogger(logger))
	r.Use(injectLogger(logger))
	r.Use(recoverer(logger))
	r.Use(securityHeaders)
	r.Use(passwordWorkLimit(4))
	r.Use(auditRetention(authEvents, cfg.AuthAuditRetentionDays, time.Now))
	if cfg.Kuma.Enabled {
		r.Use(markKumaEnabled)
	}

	// Unauthenticated operational endpoints, registered before the auth/CSRF
	// group so a container HEALTHCHECK or probe can reach them without creds.
	r.Get("/healthz", healthz(db, cfg.Version))
	r.Get("/version", versionInfo(cfg.Version))
	// Static CSS is public so the unauthenticated login page can style itself.
	r.Get("/static/app.css", staticCSS(cfg.Version))
	r.Get("/static/app.js", staticAsset("static/app.js", "text/javascript; charset=utf-8", cfg.Version))

	// Share the same trust boundary between the explicit SSO entry point and
	// authenticated application routes. Local password login remains public.
	var ssoAuth func(http.Handler) http.Handler
	if cfg.AuthEnabled && cfg.ProxyAuthHeader != "" {
		allow, skipped := parseCIDRList(cfg.ProxyAuthAllowlist)
		for _, s := range skipped {
			logger.Printf("proxy-auth: ignoring invalid allowlist entry %q", s)
		}
		role := domain.Role(cfg.ProxyAuthDefaultRole)
		if !role.Valid() {
			role = domain.RoleViewer
		}
		ssoAuth = proxyAuth(cfg.ProxyAuthHeader, allow, cfg.ProxyAuthAutoProvision, role, users, authEvents, ssoLog)
	}

	// Login routes: CSRF-protected but not session-gated (you cannot have a
	// session yet). Only present when auth is enabled.
	if cfg.AuthEnabled {
		throttle := newLoginThrottle()
		r.Group(func(r chi.Router) {
			r.Use(limitLoginBody)
			r.Use(csrfProtect(cfg.SecureCookies))
			r.Get("/login", loginForm(ssoAuth != nil))
			r.Post("/login", login(db, users, sessions, totp, throttle, authEvents, cfg.SecureCookies, ssoAuth != nil))
			if ssoAuth != nil {
				r.With(ssoAuth).Get("/login/sso", ssoLogin)
			}
			r.Get("/login/2fa", challenge2FAForm(totp))
			r.Post("/login/2fa", verify2FA(users, sessions, totp, db, throttle, authEvents, cfg.SecureCookies))
		})
	}

	repos := entityRepos{
		hosts: hosts, services: services, software: software, networks: networks,
		domains: domains, certificates: certificates, backups: backups, automations: automations,
		hardware: hardware, subscriptions: subscriptions, accounts: accounts,
		vlans:        vlans,
		reservations: reservations,
		contacts:     contacts,
		sites:        sites, locations: locations, racks: racks,
		nics: nics, ports: ports, interfaces: interfaces, addresses: addresses,
	}
	// Everything else is the application UI: optionally behind session auth and
	// always behind CSRF. Grouping scopes those middlewares to these routes
	// while inheriting the request-id/logging/recovery stack above.
	r.Group(func(r chi.Router) {
		if cfg.AuthEnabled {
			// Reverse-proxy SSO runs before session auth: when it resolves an
			// identity from a trusted proxy, sessionAuth passes the request through.
			if ssoAuth != nil {
				r.Use(ssoAuth)
			}
			r.Use(sessionAuth(sessions))
		}
		// Bound the request body before csrfProtect reads the form of every
		// unsafe request, so an oversize upload is rejected up front.
		r.Use(limitBody)
		r.Use(csrfProtect(cfg.SecureCookies))
		if cfg.AuthEnabled {
			r.Use(refreshUIAuth(users, sessions))
		}
		// Load the user's saved views for the sidebar on every UI page.
		r.Use(savedViewsMiddleware(savedViews, cat))

		// Saved list views: a per-user preference, so available to every role
		// (like /theme), not gated behind requireWrite.
		r.Get("/views", savedViewsPage(savedViews, cat))
		r.Post("/views", createSavedView(savedViews, cat))
		r.Post("/views/{id}/rename", renameSavedView(savedViews))
		r.Post("/views/{id}/delete", deleteSavedView(savedViews))

		// Self-service: available to every authenticated user regardless of role.
		if cfg.AuthEnabled {
			r.Post("/logout", logout(db, sessions, totp, authEvents, cfg.SecureCookies))
			r.Get("/account/password", changePasswordForm)
			r.Post("/account/password", changePassword(users, sessions, db, authEvents))
			r.Get("/account/tokens", listTokens(tokens))
			r.Post("/account/tokens", createToken(tokens, authEvents))
			r.Post("/account/tokens/{id}/delete", deleteToken(tokens, authEvents))
			r.Post("/account/tokens/{id}/rotate", rotateToken(db, tokens, authEvents))
			r.Post("/account/tokens/{id}/finish-rotation", finishTokenRotation(db, tokens, authEvents))
			r.Get("/account/2fa", account2FA(totp))
			r.Post("/account/2fa/setup", setup2FA(totp))
			r.Post("/account/2fa/confirm", confirm2FA(totp, db))
			r.Post("/account/2fa/disable", disable2FA(totp, db))
		}
		r.Post("/theme", setTheme(cfg.SecureCookies)) // UI preference, any role

		// Admin-only: user management. requireAdmin only meaningful with auth on.
		if cfg.AuthEnabled {
			r.Group(func(r chi.Router) {
				r.Use(requireAdmin)
				controlPage := automationControlPage(db, deps, automationRS, cfg.AutomationControl)
				r.Get("/automations/{id}/control", controlPage)
				r.Post("/automations/{id}/control", controlPage)
				r.Get("/automations/{id}/script", privateScript(db))
				r.Post("/automations/{id}/script", privateScript(db))
				r.Get("/users", listUsers(users))
				r.Post("/users", createUser(users))
				r.Post("/users/{id}/delete", deleteUser(users, db, authEvents))
				r.Get("/audit", auditLogPage(authEvents, users))
				r.Get("/health-rules", healthRuleSettingsPage(db, cfg.StaleAfterDays))
				r.Post("/health-rules", saveHealthRuleSettings(db, cfg.StaleAfterDays))
				r.Post("/health-rules/reset", resetHealthRuleSettings(db))
				r.Get("/database-backups", databaseBackupsPage(cfg.DatabaseBackups, cfg.Tasks))
				r.Post("/users/{id}/password", resetUserPassword(users, sessions, db, authEvents))
				r.Post("/users/{id}/role", updateUserRole(users, db, authEvents))
				r.Post("/users/{id}/2fa/reset", resetUser2FA(totp, sessions, authEvents, users, db))

				r.Get("/webhooks", listWebhooks(webhooks, webhookOutbox))
				r.Post("/webhooks", createWebhook(webhooks, webhookOutbox))
				r.Get("/webhooks/{id}/edit", editWebhookForm(webhooks))
				r.Post("/webhooks/{id}", updateWebhook(webhooks))
				r.Post("/webhooks/{id}/toggle", toggleWebhook(webhooks))
				r.Post("/webhooks/{id}/delete", deleteWebhook(webhooks))

				if cfg.Kuma.Enabled {
					r.Get("/kuma", kumaPage(cfg.Kuma))
					r.Post("/kuma/sync", kumaSyncNow(cfg.Kuma))
				}

				if cfg.Tasks != nil {
					r.Get("/tasks", tasksPage(cfg.Tasks))
					r.Post("/tasks/{name}/run", tasksRun(cfg.Tasks))
				}

				if cfg.DiscoveryRuns != nil {
					r.Get("/discovery/runs", discoveryRunsPage(cfg.DiscoveryRuns))
				}
			})
		}

		// Everything else: readable by all, mutations gated to writers. GET passes
		// requireWrite untouched; POST/PUT/DELETE require an effective writer.
		r.Group(func(r chi.Router) {
			if cfg.AuthEnabled {
				r.Use(requireWrite)
			}
			r.Get("/", dashboard(repos, relationships, cat, changelog, cfg.StaleAfterDays, controlEnabled))
			for _, rs := range resources {
				rs.mount(r, deps)
			}
			r.Post("/tags", addTag(tags, cat, db))
			r.Post("/tags/delete", removeTag(tags, cat))
			r.Get("/tags", tagsOverview(db, tags, cat))

			r.Get("/host-types", hostTypesPage(hostTypes))
			r.Post("/host-types", createHostType(hostTypes))
			r.Post("/host-types/{name}", updateHostType(hostTypes))
			r.Post("/host-types/{name}/delete", deleteHostType(hostTypes, hosts, hostRS, deps))
			r.Get("/custom-fields", customFieldsPage(customFields))
			r.Post("/custom-fields", createCustomField(customFields))
			r.Post("/custom-fields/{id}", updateCustomFieldLabel(customFields))
			r.Post("/custom-fields/{id}/delete", deleteCustomField(customFields))

			r.Get("/relationships", listRelationships(relationships, cat))
			r.Post("/relationships", createRelationship(relationships, cat, db))
			r.Post("/relationships/{id}/delete", deleteRelationship(relationships))
			r.Post("/journal/{id}/delete", deleteJournal(cat, deps))
			r.Get("/attachments/{id}", downloadAttachment(deps))
			r.Post("/attachments/{id}/delete", deleteAttachment(cat, deps))
			r.Get("/impact", impactView(relationships, cat))
			r.Get("/topology", topologyPage(db, cat))
			r.Get("/topology.svg", topologyDownload(db, cat))
			r.Get("/history", history(cat, changelog))
			r.Get("/checks", healthChecks(repos, relationships, cat, controlEnabled))
			r.Get("/backups/{id}/runs", backupRunsPage(db))
			r.Get("/automations/{id}/runs", automationRunsPage(db))
			r.Get("/health-report", healthReport(repos, relationships, cat, changelog, cfg.StaleAfterDays))
			r.Post("/health-report/acknowledge", acknowledgeStale(cat, changelog, db))
			r.Get("/search", searchEntities(cat, db))
			r.Get("/api/docs", apiDocsPage(resources, cfg.Version))
			r.Get("/data", showData(cat))
			r.Get("/export", exportData(db))
			r.Post("/import", importData(db, cat))
			r.Post("/import-csv", importCSV(cat, deps))
			r.Post("/import-csv/preview", previewCSV(cat, deps, previews))
			r.Post("/import-csv/apply", applyCSVPreview(deps, previews))
			mountSNMPDiscovery(r, cfg.SNMPSources, db, cat, portRS, deps)
			r.Get("/discovery/deviations", discoveryDeviations(discoverySources, db, cat))
			r.Get("/discovery", discoverySourcesLanding(netOpts, discoverySources, cfg.DiscoveryRuns, cfg.Tasks))
			for _, source := range discoverySources {
				if !source.available() {
					continue
				}
				r.Get(source.Path(), scanDiscoverySource(source, db, cat))
				r.Post(source.Path()+"/import", importDiscoverySource(source, db, cfg.Webhooks))
				r.Get(source.Path()+"/rebind", reviewDiscoveryRebind(source, db, cat))
				r.Post(source.Path()+"/rebind", replaceDiscoveryBinding(source, db, cat))
				r.Get(source.Path()+"/changes", reviewDiscoveryChanges(source, db, cat))
				r.Post(source.Path()+"/changes", applyDiscoveryChanges(source, db, cat, cfg.Webhooks))
				canonical := "/discovery/sources/" + source.Kind + "/" + source.ID
				if canonical != source.Path() {
					r.Get(canonical, scanDiscoverySource(source, db, cat))
					r.Post(canonical+"/import", importDiscoverySource(source, db, cfg.Webhooks))
					r.Get(canonical+"/rebind", reviewDiscoveryRebind(source, db, cat))
					r.Post(canonical+"/rebind", replaceDiscoveryBinding(source, db, cat))
					r.Get(canonical+"/changes", reviewDiscoveryChanges(source, db, cat))
					r.Post(canonical+"/changes", applyDiscoveryChanges(source, db, cat, cfg.Webhooks))
				}
			}
			r.Get("/discovery/network", networkForm(netOpts, hostTypes))
			r.Post("/discovery/network/scan", scanNetwork(netscan, hosts, netOpts, hostTypes))
			r.Post("/discovery/network/import", importNetwork(hosts, netOpts, db, cfg.Webhooks))
			r.Post("/certificates/{id}/probe", probeCertificate(cat, cfg.CertProber, certificates))
			r.Post("/ports/generate", generatePorts(portRS, ports, deps))
			r.Post("/hosts/{id}/agent/unbind", unbindAgent(deps, agents, hosts))
		})
	})

	// JSON API: authenticated by a bearer API token, or a session cookie for
	// reads (see apiAuth). Deliberately outside the CSRF group — writes are
	// bearer-only, which a browser never sends automatically, so there is no CSRF
	// vector. limitBody still bounds the request body.
	r.Group(func(r chi.Router) {
		r.Use(limitBody)
		if cfg.AuthEnabled {
			r.Use(apiAuth(tokens, sessions, authEvents, tokenUses))
			r.Use(requireInventoryScope)
			r.Use(requireWrite)
		}
		for _, rs := range resources {
			rs.mountAPI(r, deps)
		}
		r.Get("/api/backups/{id}/runs", backupRunsJSON(db))
		r.Post("/api/backups/{id}/runs", reportJobRun(deps, "backup"))
		r.Get("/api/automations/{id}/runs", automationRunsJSON(db))
		r.Get("/api/host-types", hostTypesJSON(hostTypes))
		r.Get("/api/search", apiSearch(cat, db))
		r.Get("/api/relationships", apiRelationships(db))
		r.Get("/api/openapi.json", openAPISpec(resources, cfg.Version))
		// /metrics is a GET: reachable with a bearer API token (Prometheus) or a
		// session cookie (logged-in browser). Not under CSRF; no creds → 401.
		r.Get("/metrics", metricsHandler(repos, relationships))
	})

	if cfg.AuthEnabled {
		if cfg.AutomationControl {
			r.Post("/api/automation-control/poll", automationControlPoll(db))
		}
		r.Method(http.MethodPut, "/api/automations/{id}/script", limitBodyBytes(maxAutomationScript, uploadPrivateScript(db)))
	}
	// A reporter can submit evidence without inventory access. Even deployments
	// with public inventory require a bearer credential for automation reports.
	r.With(limitBody, apiAuth(tokens, sessions, authEvents, tokenUses)).Post("/api/automations/{id}/runs", reportJobRun(deps, "automation"))

	// The on-host agent's report endpoint is deliberately its own group: it
	// needs apiAuth (to populate the token scope agentReport checks) but must
	// stay outside requireWrite, which calls effectiveCanWrite — and the agent
	// scope deliberately fails that (Scope.CanWrite requires ScopeReadWrite).
	// The handler enforces its own explicit scope check instead.
	r.Group(func(r chi.Router) {
		r.Use(limitBody)
		if cfg.AuthEnabled {
			r.Use(apiAuth(tokens, sessions, authEvents, tokenUses))
		}
		r.Post("/api/agent/report", agentReport(agentDeps{
			db: db, agents: storeAgentRepo{agents}, hosts: hosts, webhooks: deps.webhooks,
			createHost: func(tx *sql.Tx, h domain.Host, actor string, ev *[]webhook.Event) (int64, error) {
				return hostRS.createEntityTx(tx, deps, h, nil, actor, ev)
			},
			updateHost: func(tx *sql.Tx, h domain.Host, actor string, ev *[]webhook.Event) error {
				return hostRS.updateEntityTx(tx, deps, h, nil, actor, ev)
			},
		}))
	})
	return r
}

type impactPageData struct {
	Title         string
	Options       []entityOption
	Selected      string
	SelectedLabel string
	Impacted      []string
	Computed      bool
	Error         string
}

func impactView(rels *store.RelationshipRepo, cat entityCatalog) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		opts, err := cat.optionsContext(req.Context())
		if err != nil {
			serverError(w, req, err)
			return
		}
		data := impactPageData{Title: "Impact", Options: opts}

		ref := req.URL.Query().Get("ref")
		if ref != "" {
			typ, id, perr := parseRef(ref)
			if perr != nil {
				data.Error = perr.Error()
				render(w, req, "impact.html", data)
				return
			}
			labels := labelMap(opts)
			data.Selected = ref
			data.SelectedLabel = labelOrFallback(labels, typ, id)
			refs, err := store.Impact(rels, typ, id)
			if err != nil {
				serverError(w, req, err)
				return
			}
			data.Computed = true
			for _, r := range refs {
				data.Impacted = append(data.Impacted, labelOrFallback(labels, r.Type, r.ID))
			}
		}
		render(w, req, "impact.html", data)
	}
}

type checksPageData struct {
	AutomationGroups   []attentionGroup
	Title              string
	WithinDays         int
	UnbackedServices   []domain.Service
	ExpiringCerts      []domain.Certificate
	ExpiringWarranties []domain.Hardware
	RenewalsDue        []domain.Subscription
}

func healthChecks(repos entityRepos, rels *store.RelationshipRepo, cat entityCatalog, controlEnabled bool) http.HandlerFunc {
	const withinDays = 30
	return func(w http.ResponseWriter, req *http.Request) {
		svcList, err := repos.services.List()
		if err != nil {
			serverError(w, req, err)
			return
		}
		certList, err := repos.certificates.List()
		if err != nil {
			serverError(w, req, err)
			return
		}
		hwList, err := repos.hardware.List()
		if err != nil {
			serverError(w, req, err)
			return
		}
		subList, err := repos.subscriptions.List()
		if err != nil {
			serverError(w, req, err)
			return
		}
		relList, err := rels.List()
		if err != nil {
			serverError(w, req, err)
			return
		}
		now := time.Now()
		automationGroups, err := automationAttentionGroups(req.Context(), cat, controlEnabled, now)
		if err != nil {
			serverError(w, req, err)
			return
		}
		render(w, req, "checks.html", checksPageData{
			AutomationGroups:   automationGroups,
			Title:              "Checks",
			WithinDays:         withinDays,
			UnbackedServices:   domain.ServicesWithoutBackup(svcList, relList),
			ExpiringCerts:      domain.ExpiringSoon(certList, now, withinDays),
			ExpiringWarranties: domain.WarrantyExpiring(hwList, now, withinDays),
			RenewalsDue:        domain.RenewalsDue(subList, now, withinDays),
		})
	}
}

type relationshipView struct {
	ID                       int64
	FromLabel, Kind, ToLabel string
}

type relationshipsPageData struct {
	Title         string
	Relationships []relationshipView
	Options       []entityOption
	Kinds         []string
	Error         string
	Draft         relationshipDraft
}

// Keep submitted references as strings: an invalid or deleted endpoint must
// remain visible instead of silently selecting the first available entity.
type relationshipDraft struct{ From, Kind, To string }

func renderRelationships(w http.ResponseWriter, r *http.Request, rels *store.RelationshipRepo, cat entityCatalog, errMsg string) {
	opts, err := cat.optionsContext(r.Context())
	if err != nil {
		serverError(w, r, err)
		return
	}
	labels := labelMap(opts)
	all, err := rels.List()
	if err != nil {
		serverError(w, r, err)
		return
	}
	views := make([]relationshipView, 0, len(all))
	for _, rel := range all {
		views = append(views, relationshipView{
			ID:        rel.ID,
			FromLabel: labelOrFallback(labels, rel.FromType, rel.FromID),
			Kind:      rel.Kind,
			ToLabel:   labelOrFallback(labels, rel.ToType, rel.ToID),
		})
	}
	var draft relationshipDraft
	if errMsg != "" && r.Method == http.MethodPost {
		draft = relationshipDraft{From: r.FormValue("from"), Kind: r.FormValue("kind"), To: r.FormValue("to")}
	}
	render(w, r, "relationships.html", relationshipsPageData{
		Title: "Relationships", Relationships: views, Options: opts,
		Kinds: domain.RelationshipKinds, Error: errMsg, Draft: draft,
	})
}

func listRelationships(rels *store.RelationshipRepo, cat entityCatalog) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		renderRelationships(w, req, rels, cat, "")
	}
}

func createRelationship(rels *store.RelationshipRepo, cat entityCatalog, db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		fromType, fromID, errFrom := parseRef(req.FormValue("from"))
		toType, toID, errTo := parseRef(req.FormValue("to"))
		rel := domain.Relationship{
			FromType: fromType, FromID: fromID,
			ToType: toType, ToID: toID, Kind: req.FormValue("kind"),
		}
		if errFrom != nil {
			renderRelationships(w, req, rels, cat, errFrom.Error())
			return
		}
		if errTo != nil {
			renderRelationships(w, req, rels, cat, errTo.Error())
			return
		}
		if err := rel.Validate(); err != nil {
			renderRelationships(w, req, rels, cat, err.Error())
			return
		}
		// Both endpoints are checked in the insert's transaction, so a
		// concurrent delete cannot leave the edge pointing at nothing.
		err := store.WithTx(db, func(tx *sql.Tx) error {
			if err := cat.existsTx(tx, rel.FromType, rel.FromID); err != nil {
				return err
			}
			if err := cat.existsTx(tx, rel.ToType, rel.ToID); err != nil {
				return err
			}
			_, err := rels.WithTx(tx).Create(rel)
			return err
		})
		if errors.Is(err, store.ErrNotFound) {
			renderRelationships(w, req, rels, cat, "that entity no longer exists")
			return
		}
		if err != nil {
			serverError(w, req, err)
			return
		}
		http.Redirect(w, req, "/relationships", http.StatusSeeOther)
	}
}

func deleteRelationship(rels *store.RelationshipRepo) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		id, err := strconv.ParseInt(chi.URLParam(req, "id"), 10, 64)
		if err != nil {
			http.Error(w, "invalid id", http.StatusBadRequest)
			return
		}
		if err := rels.Delete(id); err != nil {
			serverError(w, req, err)
			return
		}
		http.Redirect(w, req, "/relationships", http.StatusSeeOther)
	}
}

type tagEntity struct {
	Label string
	URL   string
}

type tagsOverviewData struct {
	Title    string
	Counts   []tagCountView
	Selected string
	Entities []tagEntity
}

type tagCountView struct {
	store.TagCount
	URL string
}

func tagsOverview(db *sql.DB, tags *store.TagRepo, cat entityCatalog) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		// Decide between the tag cloud and a drilldown on whether a name was
		// actually requested, not on its normalized form — otherwise a query
		// like ?name=# (which normalizes to "") would silently show the cloud.
		raw := strings.TrimSpace(req.URL.Query().Get("name"))
		if raw == "" {
			counts, err := tags.Counts()
			if err != nil {
				serverError(w, req, err)
				return
			}
			views := make([]tagCountView, 0, len(counts))
			for _, count := range counts {
				// The query accepts raw tag input. Escape a stored leading '#'
				// so normalizing that input once preserves the canonical name.
				queryName := count.Name
				if strings.HasPrefix(queryName, "#") {
					queryName = "#" + queryName
				}
				views = append(views, tagCountView{TagCount: count, URL: "/tags?name=" + url.QueryEscape(queryName)})
			}
			render(w, req, "tags_overview.html", tagsOverviewData{Title: "Tags", Counts: views})
			return
		}

		name := domain.NormalizeTag(raw)
		entities, err := tagEntities(req.Context(), db, tags, cat, raw)
		if err != nil {
			serverError(w, req, err)
			return
		}
		// Keep the view in drilldown mode (Selected non-empty) even when the
		// requested name normalizes away, so it shows "no entities" not the cloud.
		selected := name
		if selected == "" {
			selected = raw
		}
		render(w, req, "tags_overview.html", tagsOverviewData{
			Title: "Tags", Selected: selected, Entities: entities,
		})
	}
}

func addTag(tags *store.TagRepo, cat entityCatalog, db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		entityType := req.FormValue("entity_type")
		entityID, err := strconv.ParseInt(req.FormValue("entity_id"), 10, 64)
		if err != nil {
			http.Error(w, "invalid entity id", http.StatusBadRequest)
			return
		}
		tag := domain.Tag{EntityType: entityType, EntityID: entityID, Name: req.FormValue("tag")}
		if err := tag.Validate(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		err = store.WithTx(db, func(tx *sql.Tx) error {
			if err := cat.existsTx(tx, entityType, entityID); err != nil {
				return err
			}
			return tags.WithTx(tx).Add(tag)
		})
		if err != nil {
			notFoundOrServerError(w, req, entityType, err)
			return
		}
		http.Redirect(w, req, detailReturnPath(req, cat.path(entityType, entityID)), http.StatusSeeOther)
	}
}

func removeTag(tags *store.TagRepo, cat entityCatalog) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		id, err := strconv.ParseInt(req.FormValue("id"), 10, 64)
		if err != nil {
			http.Error(w, "invalid id", http.StatusBadRequest)
			return
		}
		if err := tags.Delete(id); err != nil {
			serverError(w, req, err)
			return
		}
		entityType := req.FormValue("entity_type")
		entityID, err := strconv.ParseInt(req.FormValue("entity_id"), 10, 64)
		_, registered := cat.resource(entityType)
		if err != nil || entityID <= 0 || !registered {
			// The tag is gone; with no valid entity to return to, fall back to the
			// overview. Never let an unknown type become a URL: a leading slash
			// or backslash could turn the fallback path into an external redirect.
			http.Redirect(w, req, "/tags", http.StatusSeeOther)
			return
		}
		http.Redirect(w, req, detailReturnPath(req, cat.path(entityType, entityID)), http.StatusSeeOther)
	}
}

// siteLabel resolves a Location's soft site_id to a display name.
func siteLabel(sites *store.SiteRepo, id int64) string {
	if id == 0 {
		return "—"
	}
	s, err := sites.Get(id)
	if err != nil {
		return "(unknown)"
	}
	return s.Name
}

// locationLabel resolves a Rack's soft location_id to a display name.
func locationLabel(locations *store.LocationRepo, id int64) string {
	if id == 0 {
		return "—"
	}
	l, err := locations.Get(id)
	if err != nil {
		return "(unknown)"
	}
	return l.Name
}

// vlanLabel resolves a Network's soft vlan_id to a display name.
func vlanLabel(vlans *store.VLANRepo, id int64) string {
	if id == 0 {
		return "—"
	}
	v, err := vlans.Get(id)
	if err != nil {
		return "(unknown)"
	}
	return fmt.Sprintf("VLAN %d (%s)", v.VID, v.Name)
}

// ownerOptions lists every host and hardware item as port-owner options for
// the port form's combined owner select ("type:id" values).
func ownerOptions(hosts *store.HostRepo, hardware *store.HardwareRepo) ([]entityOption, error) {
	opts := []entityOption{}
	hs, err := hosts.List()
	if err != nil {
		return nil, err
	}
	for _, h := range hs {
		opts = append(opts, entityOptionOf("host", h.ID, h.Name))
	}
	hw, err := hardware.List()
	if err != nil {
		return nil, err
	}
	for _, h := range hw {
		opts = append(opts, entityOptionOf("hardware", h.ID, h.Name))
	}
	return opts, nil
}

// ownedPortsChildren lists the ports owned by (ownerType, ownerID) as a
// detail-page children section.
func ownedPortsChildren(ports *store.PortRepo, ownerType string, ownerID int64, cat entityCatalog) (*childrenSection, error) {
	list, err := ports.List()
	if err != nil {
		return nil, err
	}
	items := []childRef{}
	for _, p := range list {
		if p.OwnerType != ownerType || p.OwnerID != ownerID {
			continue
		}
		items = append(items, childRef{Label: portChildLabel(p), Path: cat.path("port", p.ID), Connected: p.PeerPortID != 0})
	}
	return &childrenSection{Title: "Ports", Items: items}, nil
}

// portChildLabel renders one port line for a parent's Ports section: the name,
// the NIC attribution in parentheses, and the connected peer after "⇄".
func portChildLabel(p domain.Port) string {
	label := p.Name
	if p.NICName != "" {
		label += " (" + p.NICName + ")"
	}
	if p.MgmtOnly {
		label += " [mgmt]"
	}
	if p.PeerLabel != "" {
		label += " ⇄ " + p.PeerLabel
	}
	return label
}

// reservationNetworkLabel resolves a Reservation's soft network_id to a name.
func reservationNetworkLabel(networks *store.NetworkRepo, id int64) string {
	if id == 0 {
		return "—"
	}
	n, err := networks.Get(id)
	if err != nil {
		return "(unknown)"
	}
	return n.Name
}

// rackLabel resolves an occupant's soft rack_id to a display name.
func rackLabel(racks *store.RackRepo, id int64) string {
	if id == 0 {
		return "—"
	}
	k, err := racks.Get(id)
	if err != nil {
		return "(unknown)"
	}
	return k.Name
}

// rackPosLabel formats an occupant's U position + height for the detail page.
func rackPosLabel(rackID int64, position, uHeight int) string {
	if rackID == 0 {
		return "—"
	}
	return fmt.Sprintf("%d (%dU)", position, uHeight)
}

// livenessLabel renders a LivenessStatus for the detail page's plain-text row.
func livenessLabel(s *domain.LivenessStatus) string {
	if s == nil {
		return "—"
	}
	if s.Status == domain.LivenessDown {
		if s.LastError != "" {
			return "down · " + s.LastError
		}
		return "down"
	}
	return "up · checked " + s.CheckedAt.Format("2006-01-02 15:04")
}

// parseIPs splits a comma-separated field into trimmed, non-empty values.
func parseIPs(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}
