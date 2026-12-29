package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Dealisto/almanaut/internal/domain"
)

// Snapshot is the full inventory in a form that round-trips through YAML.
type Snapshot struct {
	Interfaces     []domain.NetworkInterface `yaml:"network_interfaces"`
	IPAddresses    []domain.IPAddress        `yaml:"ip_addresses"`
	Version        int                       `yaml:"version"`
	HostTypes      []domain.HostType         `yaml:"host_types"`
	Hosts          []domain.Host             `yaml:"hosts"`
	Services       []domain.Service          `yaml:"services"`
	Software       []domain.Software         `yaml:"software"`
	Networks       []domain.Network          `yaml:"networks"`
	Domains        []domain.Domain           `yaml:"domains"`
	Certificates   []domain.Certificate      `yaml:"certificates"`
	Automations    []domain.Automation       `yaml:"automations"`
	Backups        []domain.Backup           `yaml:"backups"`
	Hardware       []domain.Hardware         `yaml:"hardware"`
	Subscriptions  []domain.Subscription     `yaml:"subscriptions"`
	Accounts       []domain.Account          `yaml:"accounts"`
	VLANs          []domain.VLAN             `yaml:"vlans"`
	Reservations   []domain.Reservation      `yaml:"reservations"`
	Contacts       []domain.Contact          `yaml:"contacts"`
	Sites          []domain.Site             `yaml:"sites"`
	Locations      []domain.Location         `yaml:"locations"`
	Racks          []domain.Rack             `yaml:"racks"`
	NICs           []domain.NIC              `yaml:"nics"`
	Ports          []domain.Port             `yaml:"ports"`
	Relationships  []domain.Relationship     `yaml:"relationships"`
	Tags           []domain.Tag              `yaml:"tags"`
	JournalEntries []domain.JournalEntry     `yaml:"journal_entries"`

	DiscoveryBindings []domain.DiscoveryBinding    `yaml:"discovery_bindings"`
	CustomFieldDefs   []domain.CustomFieldDef      `yaml:"custom_field_defs"`
	CustomFieldValues []domain.CustomFieldValueRow `yaml:"custom_field_values"`
}

// Export gathers the entire inventory into a Snapshot, reusing the existing
// per-repo List() read paths. The first List error (in field order) is
// returned; later lists short-circuit once err is set.
//
// Every list runs inside a single read transaction so the snapshot is
// internally consistent: without it a concurrent write between two lists could
// produce a YAML dump with, say, a relationship pointing at a host that the
// hosts list no longer contains — a corruption only discovered at re-import.
// WAL gives the transaction a stable view, and reading through the tx keeps
// every list on the one connection (no second-connection deadlock).
//
// It begins ReadOnly so it opts out of the _txlock=immediate mode Open sets
// (see its doc comment): this transaction only reads, and taking the write
// lock for the whole time it takes to read every table would block every
// writer for the duration of an export. WAL already gives it the stable
// snapshot it needs without any lock.
func Export(db *sql.DB) (Snapshot, error) {
	return ExportContext(context.Background(), db)
}

// ExportContext stops gathering the snapshot when the caller cancels.
func ExportContext(ctx context.Context, db *sql.DB) (Snapshot, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Snapshot{}, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback() // read-only: always roll back, nothing to commit

	var listErr error
	snap := Snapshot{
		Version:           snapshotVersion,
		Interfaces:        exportList(&listErr, NewInterfaceRepo(db).WithTx(tx).List),
		IPAddresses:       exportList(&listErr, NewIPAddressRepo(db).WithTx(tx).List),
		DiscoveryBindings: exportList(&listErr, NewDiscoveryBindingRepo(db).WithTx(tx).List),
		HostTypes:         exportList(&listErr, NewHostTypeRepo(db).WithTx(tx).List),
		Hosts:             exportList(&listErr, NewHostRepo(db).WithTx(tx).List),
		Services:          exportList(&listErr, NewServiceRepo(db).WithTx(tx).List),
		Software:          exportList(&listErr, NewSoftwareRepo(db).WithTx(tx).List),
		Networks:          exportList(&listErr, NewNetworkRepo(db).WithTx(tx).List),
		Domains:           exportList(&listErr, NewDomainRepo(db).WithTx(tx).List),
		Certificates:      exportList(&listErr, NewCertificateRepo(db).WithTx(tx).List),
		Automations:       exportList(&listErr, NewAutomationRepo(db).WithTx(tx).List),
		Backups:           exportList(&listErr, NewBackupRepo(db).WithTx(tx).List),
		Hardware:          exportList(&listErr, NewHardwareRepo(db).WithTx(tx).List),
		Subscriptions:     exportList(&listErr, NewSubscriptionRepo(db).WithTx(tx).List),
		Accounts:          exportList(&listErr, NewAccountRepo(db).WithTx(tx).List),
		VLANs:             exportList(&listErr, NewVLANRepo(db).WithTx(tx).List),
		Reservations:      exportList(&listErr, NewReservationRepo(db).WithTx(tx).List),
		Contacts:          exportList(&listErr, NewContactRepo(db).WithTx(tx).List),
		Sites:             exportList(&listErr, NewSiteRepo(db).WithTx(tx).List),
		Locations:         exportList(&listErr, NewLocationRepo(db).WithTx(tx).List),
		Racks:             exportList(&listErr, NewRackRepo(db).WithTx(tx).List),
		NICs:              exportList(&listErr, NewNICRepo(db).WithTx(tx).List),
		Ports:             exportList(&listErr, NewPortRepo(db).WithTx(tx).List),
		Relationships:     exportList(&listErr, NewRelationshipRepo(db).WithTx(tx).List),
		Tags:              exportList(&listErr, NewTagRepo(db).WithTx(tx).List),
		JournalEntries:    exportList(&listErr, NewJournalRepo(db).WithTx(tx).List),
		CustomFieldDefs:   exportList(&listErr, NewCustomFieldRepo(db).WithTx(tx).ListAllDefs),
		CustomFieldValues: exportList(&listErr, NewCustomFieldRepo(db).WithTx(tx).ListAllValues),
	}
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	if listErr != nil {
		return Snapshot{}, listErr
	}
	// Import accepts tag input syntax and removes one leading '#'. Escape a
	// literal prefix already stored in a name so restoring our own export
	// neither renames it nor collides with a distinct tag without that prefix.
	for i := range snap.Tags {
		if strings.HasPrefix(snap.Tags[i].Name, "#") {
			snap.Tags[i].Name = "#" + snap.Tags[i].Name
		}
	}
	for i := range snap.Automations {
		snap.Automations[i].MonitoringSince = ""
	}
	return snap, nil
}

// exportList calls list and records any error in *err, returning nil once a
// prior list has already failed so the caller keeps the first error.
func exportList[T any](err *error, list func() ([]T, error)) []T {
	if *err != nil {
		return nil
	}
	items, e := list()
	if e != nil {
		*err = e
	}
	return items
}

// snapshotVersion is the Snapshot format Export writes and Import reads.
const snapshotVersion = 6

// ImportValidationError identifies invalid snapshot input whose message can be
// shown to the user. Database and transaction failures remain ordinary errors
// so callers can log them without exposing storage details to clients.
type ImportValidationError struct{ err error }

func (e *ImportValidationError) Error() string { return e.err.Error() }
func (e *ImportValidationError) Unwrap() error { return e.err }

// Import replaces the entire inventory with snap, in a single transaction.
// It validates every record first (aborting before any delete on the first
// error), then clears all tables and re-inserts each row with its original id
// so relationship and tag references stay valid. Any failure rolls back.
//
// Rows outside the snapshot that are keyed by entity id are reconciled with
// the new inventory: see reconcileSideTables.
func Import(db *sql.DB, snap Snapshot) error {
	return ImportContext(context.Background(), db, snap)
}

// ImportContext validates and replaces inventory, rolling back pending work if
// the caller cancels before commit starts. Import remains available to jobs.
func ImportContext(ctx context.Context, db *sql.DB, snap Snapshot) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if snap.Version < 1 {
		return &ImportValidationError{fmt.Errorf("snapshot version must be at least 1")}
	}
	if snap.Version > snapshotVersion {
		return &ImportValidationError{fmt.Errorf("snapshot version %d is newer than this almanaut supports (%d)", snap.Version, snapshotVersion)}
	}
	// Older snapshots predate the catalog and contain only built-in types.
	if snap.Version < 2 && len(snap.HostTypes) == 0 {
		snap.HostTypes = domain.DefaultHostTypes()
	}
	if err := validateDiscoveryBindings(snap); err != nil {
		return &ImportValidationError{err}
	}
	if err := validateStructuredNetwork(snap); err != nil {
		return &ImportValidationError{err}
	}
	if err := validateHostTypes(snap); err != nil {
		return &ImportValidationError{err}
	}
	for _, err := range []error{
		validateAll("interface", snap.Interfaces, func(v domain.NetworkInterface) int64 { return v.ID }),
		validateAll("ipaddress", snap.IPAddresses, func(v domain.IPAddress) int64 { return v.ID }),
		validateAll("host", snap.Hosts, func(h domain.Host) int64 { return h.ID }),
		validateAll("service", snap.Services, func(s domain.Service) int64 { return s.ID }),
		validateAll("software", snap.Software, func(s domain.Software) int64 { return s.ID }),
		validateAll("network", snap.Networks, func(n domain.Network) int64 { return n.ID }),
		validateAll("domain", snap.Domains, func(d domain.Domain) int64 { return d.ID }),
		validateAll("certificate", snap.Certificates, func(c domain.Certificate) int64 { return c.ID }),
		validateAll("automation", snap.Automations, func(a domain.Automation) int64 { return a.ID }),
		validateAll("backup", snap.Backups, func(b domain.Backup) int64 { return b.ID }),
		validateAll("hardware", snap.Hardware, func(h domain.Hardware) int64 { return h.ID }),
		validateAll("subscription", snap.Subscriptions, func(s domain.Subscription) int64 { return s.ID }),
		validateAll("account", snap.Accounts, func(a domain.Account) int64 { return a.ID }),
		validateAll("vlan", snap.VLANs, func(v domain.VLAN) int64 { return v.ID }),
		validateAll("reservation", snap.Reservations, func(v domain.Reservation) int64 { return v.ID }),
		validateAll("contact", snap.Contacts, func(c domain.Contact) int64 { return c.ID }),
		validateAll("site", snap.Sites, func(s domain.Site) int64 { return s.ID }),
		validateAll("location", snap.Locations, func(l domain.Location) int64 { return l.ID }),
		validateAll("rack", snap.Racks, func(k domain.Rack) int64 { return k.ID }),
		validateAll("nic", snap.NICs, func(n domain.NIC) int64 { return n.ID }),
		validateAll("port", snap.Ports, func(p domain.Port) int64 { return p.ID }),
		validateAll("relationship", snap.Relationships, func(r domain.Relationship) int64 { return r.ID }),
		validateAll("tag", snap.Tags, func(t domain.Tag) int64 { return t.ID }),
		validateAll("journal_entry", snap.JournalEntries, func(e domain.JournalEntry) int64 { return e.ID }),
		validateAll("custom_field_def", snap.CustomFieldDefs, func(d domain.CustomFieldDef) int64 { return d.ID }),
		validateAll("custom_field_value", snap.CustomFieldValues, func(v domain.CustomFieldValueRow) int64 { return v.ID }),
	} {
		if err != nil {
			return &ImportValidationError{err}
		}
	}

	snap, skipped := dropDanglingRefs(snap)
	// dropDanglingRefs copies the surviving rows, so normalization never
	// changes the caller's snapshot. Missing or mismatched definitions retain
	// their legacy skip behavior before typed values are checked.
	fieldKinds := make(map[int64]domain.CustomFieldKind, len(snap.CustomFieldDefs))
	for _, def := range snap.CustomFieldDefs {
		fieldKinds[def.ID] = def.Kind
	}
	values := snap.CustomFieldValues[:0]
	for _, value := range snap.CustomFieldValues {
		normalized, err := domain.ValidateCustomFieldValue(fieldKinds[value.DefID], value.Value)
		if err != nil {
			return &ImportValidationError{fmt.Errorf("custom field value %d (definition %d): %w", value.ID, value.DefID, err)}
		}
		value.Value = normalized
		// Match SetForEntity: an empty text, number or date is unset, not a
		// stored empty value that can override a standard list column.
		if normalized != "" {
			values = append(values, value)
		}
	}
	snap.CustomFieldValues = values
	type tagKey struct {
		entityType string
		entityID   int64
		name       string
	}
	type customValueKey struct {
		entityType      string
		entityID, defID int64
	}
	for _, err := range []error{
		validateUniqueImportKeys("tag", snap.Tags, func(t domain.Tag) int64 { return t.ID }, func(t domain.Tag) tagKey {
			return tagKey{t.EntityType, t.EntityID, domain.NormalizeTag(t.Name)}
		}),
		validateUniqueImportKeys("custom field definition", snap.CustomFieldDefs, func(d domain.CustomFieldDef) int64 { return d.ID }, func(d domain.CustomFieldDef) [2]string {
			return [2]string{d.EntityType, d.Name}
		}),
		validateUniqueImportKeys("custom field value", snap.CustomFieldValues, func(v domain.CustomFieldValueRow) int64 { return v.ID }, func(v domain.CustomFieldValueRow) customValueKey {
			return customValueKey{v.EntityType, v.EntityID, v.DefID}
		}),
	} {
		if err != nil {
			return &ImportValidationError{err}
		}
	}
	ports, unlinked, err := pairPortLinks(snap.Ports)
	if err != nil {
		return &ImportValidationError{err}
	}
	ports, unattributed, err := checkPortNICs(ports, snap.NICs)
	if err != nil {
		return &ImportValidationError{err}
	}
	snap.Ports = ports
	skipped += unlinked + unattributed

	return WithTxContext(ctx, db, func(tx *sql.Tx) error {
		if err := replaceInventory(tx, snap); err != nil {
			if c := automationDetachConstraint(err); c != nil {
				return &ImportValidationError{c}
			}
			return err
		}
		if err := reconcileSideTables(tx); err != nil {
			return err
		}
		n := len(snap.DiscoveryBindings) + len(snap.HostTypes) + len(snap.Hosts) + len(snap.Services) + len(snap.Software) + len(snap.Networks) + len(snap.Domains) +
			len(snap.Certificates) + len(snap.Backups) + len(snap.Automations) + len(snap.Hardware) +
			len(snap.Subscriptions) + len(snap.Accounts) + len(snap.VLANs) + len(snap.Reservations) + len(snap.Contacts) +
			len(snap.Sites) + len(snap.Locations) + len(snap.Racks) +
			len(snap.NICs) + len(snap.Ports) +
			len(snap.Relationships) + len(snap.Tags) + len(snap.JournalEntries) +
			len(snap.CustomFieldDefs) + len(snap.CustomFieldValues)
		changes := []domain.FieldChange{{Field: "records", New: fmt.Sprintf("%d", n)}}
		if skipped > 0 {
			changes = append(changes, domain.FieldChange{Field: "dangling references skipped", New: fmt.Sprintf("%d", skipped)})
		}
		return NewChangelogRepo(db).WithTx(tx).Create(ChangeEvent{
			EntityType: "", EntityID: 0, Label: "inventory", Action: domain.ActionImport,
			Changes:   changes,
			CreatedAt: time.Now().UTC().Format(time.RFC3339),
		})
	})
}

// validateUniqueImportKeys reports conflicting natural keys before SQLite sees
// them, preserving actionable input errors without exposing database failures.
func validateUniqueImportKeys[T any, K comparable](label string, items []T, id func(T) int64, key func(T) K) error {
	seen := make(map[K]int64, len(items))
	for _, item := range items {
		k := key(item)
		if previous, exists := seen[k]; exists {
			return fmt.Errorf("%s %d duplicates %s %d", label, id(item), label, previous)
		}
		seen[k] = id(item)
	}
	return nil
}

// inventoryTables are the tables a Snapshot carries, one per Snapshot list:
// Import clears and refills exactly these. TestEveryTableIsClassified fails
// when a migration adds a table that is in neither this list nor one of the
// documented exclusions, so a new entity cannot silently miss the export.
var inventoryTables = []string{"ip_addresses", "network_interfaces", "discovery_bindings", "automations", "hosts", "host_types", "services", "software", "networks", "domains", "certificates", "backups", "hardware", "subscriptions", "accounts", "vlans", "ip_reservations", "contacts", "sites", "locations", "racks", "nics", "ports", "relationships", "tags", "journal_entries", "custom_field_values", "custom_field_definitions"}

// replaceInventory clears every table and re-inserts snap within tx. It must run
// inside WithTx, which owns begin/commit/rollback and is panic-safe, so any
// failure rolls the whole replacement back.
func replaceInventory(tx *sql.Tx, snap Snapshot) error {
	for _, table := range inventoryTables {
		if _, err := tx.Exec("DELETE FROM " + table); err != nil {
			return fmt.Errorf("clear %s: %w", table, err)
		}
	}

	// insert runs one INSERT and tags any failure with the entity label and id.
	insert := func(label string, id int64, query string, args ...any) error {
		if _, err := tx.Exec(query, args...); err != nil {
			return fmt.Errorf("insert %s %d: %w", label, id, err)
		}
		return nil
	}

	for _, v := range snap.Interfaces {
		if err := insert("interface", v.ID, `INSERT INTO network_interfaces (id,owner_type,owner_id,name,kind,port_id,vlan_id,mac,mtu,enabled,notes) VALUES (?,?,?,?,?,?,?,?,?,?,?)`, v.ID, v.OwnerType, v.OwnerID, v.Name, v.Kind, v.PortID, v.VLANID, v.MAC, v.MTU, v.Enabled, v.Notes); err != nil {
			return err
		}
	}
	for _, v := range snap.IPAddresses {
		prefix, _ := domain.ParseInterfaceAddress(v.Address)
		if err := insert("ipaddress", v.ID, `INSERT INTO ip_addresses (id,address,interface_id,status,dns_name,notes) VALUES (?,?,?,?,?,?)`, v.ID, prefix.String(), v.InterfaceID, v.Status, v.DNSName, v.Notes); err != nil {
			return err
		}
	}
	for _, t := range snap.HostTypes {
		if _, err := tx.Exec(`INSERT INTO host_types (name, label) VALUES (?, ?)`, t.Name, t.Label); err != nil {
			return fmt.Errorf("insert host type %q: %w", t.Name, err)
		}
	}
	for _, h := range snap.Hosts {
		ips := h.IPs
		if ips == nil {
			ips = []string{}
		}
		raw, err := json.Marshal(ips)
		if err != nil {
			return fmt.Errorf("marshal ips for host %d: %w", h.ID, err)
		}
		if err := insert("host", h.ID,
			`INSERT INTO hosts (id, name, type, os, cpu, ram, disk, status, ips, notes, rack_id, rack_position, u_height, check_address, agent_protected_fields)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			h.ID, h.Name, h.Type, h.OS, h.CPU, h.RAM, h.Disk, h.Status, string(raw), h.Notes, h.RackID, h.RackPosition, h.UHeight, h.CheckAddress, encodeAgentProtection(h.AgentProtectedFields)); err != nil {
			return err
		}
	}
	automations := &AutomationRepo{db: tx}
	for _, a := range snap.Automations {
		if _, err := automations.insert(a, &a.ID); err != nil {
			var invalid *ConstraintError
			if errors.As(err, &invalid) {
				return &ImportValidationError{fmt.Errorf("automation %d: %w", a.ID, invalid)}
			}
			return fmt.Errorf("insert automation %d: %w", a.ID, err)
		}
	}
	for _, s := range snap.Services {
		if err := insert("service", s.ID,
			`INSERT INTO services (id, name, kind, url, ports, category, notes, check_address)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			s.ID, s.Name, s.Kind, s.URL, s.Ports, s.Category, s.Notes, s.CheckAddress); err != nil {
			return err
		}
	}
	for _, b := range snap.DiscoveryBindings {
		if _, err := tx.Exec(`INSERT INTO discovery_bindings (source, external_id, entity_type, entity_id) VALUES (?, ?, ?, ?)`, b.Source, b.ExternalID, b.EntityType, b.EntityID); err != nil {
			return fmt.Errorf("insert discovery binding %q: %w", b.ExternalID, err)
		}
	}
	for _, v := range snap.VLANs {
		if err := insert("vlan", v.ID,
			`INSERT INTO vlans (id, name, vid, notes) VALUES (?, ?, ?, ?)`,
			v.ID, v.Name, v.VID, v.Notes); err != nil {
			return err
		}
	}
	for _, s := range snap.Software {
		if err := insert("software", s.ID,
			`INSERT INTO software (id, name, version, subtype, notes) VALUES (?, ?, ?, ?, ?)`,
			s.ID, s.Name, s.Version, s.Subtype, s.Notes); err != nil {
			return err
		}
	}
	for _, n := range snap.Networks {
		if err := insert("network", n.ID,
			`INSERT INTO networks (id, name, cidr, vlan_id, gateway, notes)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			n.ID, n.Name, n.CIDR, n.VLANID, n.Gateway, n.Notes); err != nil {
			return err
		}
	}
	for _, v := range snap.Reservations {
		if err := insert("reservation", v.ID,
			`INSERT INTO ip_reservations (id, network_id, name, start_ip, end_ip, notes)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			v.ID, v.NetworkID, v.Name, v.StartIP, v.EndIP, v.Notes); err != nil {
			return err
		}
	}
	for _, d := range snap.Domains {
		if err := insert("domain", d.ID,
			`INSERT INTO domains (id, fqdn, provider, notes) VALUES (?, ?, ?, ?)`,
			d.ID, d.FQDN, d.Provider, d.Notes); err != nil {
			return err
		}
	}
	for _, c := range snap.Certificates {
		if err := insert("certificate", c.ID,
			`INSERT INTO certificates (id, subject, issuer, expires_on, auto_renew, notes, probe_target)
			 VALUES (?, ?, ?, ?, ?, ?, ?)`,
			c.ID, c.Subject, c.Issuer, c.ExpiresOn, boolToInt(c.AutoRenew), c.Notes, c.ProbeTarget); err != nil {
			return err
		}
	}
	for _, b := range snap.Backups {
		if err := insert("backup", b.ID,
			`INSERT INTO backups (id, source, destination, frequency, last_run, notes, expected_interval_hours)
			 VALUES (?, ?, ?, ?, ?, ?, COALESCE(?,0))`,
			b.ID, b.Source, b.Destination, b.Frequency, b.LastRun, b.Notes, b.ExpectedIntervalHours); err != nil {
			return err
		}
	}
	for _, h := range snap.Hardware {
		if err := insert("hardware", h.ID,
			`INSERT INTO hardware (id, name, kind, manufacturer, model, serial, location, purchase_date, warranty_end, status, notes, rack_id, rack_position, u_height)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			h.ID, h.Name, h.Kind, h.Manufacturer, h.Model, h.Serial, h.Location, h.PurchaseDate, h.WarrantyEnd, h.Status, h.Notes, h.RackID, h.RackPosition, h.UHeight); err != nil {
			return err
		}
	}
	for _, s := range snap.Subscriptions {
		if err := insert("subscription", s.ID,
			`INSERT INTO subscriptions (id, name, kind, provider, amount, currency, billing_cycle, renewal_date, auto_renew, status, notes)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			s.ID, s.Name, s.Kind, s.Provider, s.Amount, s.Currency, s.BillingCycle, s.RenewalDate, boolToInt(s.AutoRenew), s.Status, s.Notes); err != nil {
			return err
		}
	}
	for _, a := range snap.Accounts {
		if err := insert("account", a.ID,
			`INSERT INTO accounts (id, name, kind, username, password_manager, secret_ref, url, status, notes)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			a.ID, a.Name, a.Kind, a.Username, a.PasswordManager, a.SecretRef, a.URL, a.Status, a.Notes); err != nil {
			return err
		}
	}
	for _, c := range snap.Contacts {
		if err := insert("contact", c.ID,
			`INSERT INTO contacts (id, name, email, phone, role, organization, notes)
			 VALUES (?, ?, ?, ?, ?, ?, ?)`,
			c.ID, c.Name, c.Email, c.Phone, c.Role, c.Organization, c.Notes); err != nil {
			return err
		}
	}
	for _, s := range snap.Sites {
		if err := insert("site", s.ID,
			`INSERT INTO sites (id, name, address, notes) VALUES (?, ?, ?, ?)`,
			s.ID, s.Name, s.Address, s.Notes); err != nil {
			return err
		}
	}
	for _, l := range snap.Locations {
		if err := insert("location", l.ID,
			`INSERT INTO locations (id, name, site_id, notes) VALUES (?, ?, ?, ?)`,
			l.ID, l.Name, l.SiteID, l.Notes); err != nil {
			return err
		}
	}
	for _, k := range snap.Racks {
		if err := insert("rack", k.ID,
			`INSERT INTO racks (id, name, location_id, u_height, notes) VALUES (?, ?, ?, ?, ?)`,
			k.ID, k.Name, k.LocationID, k.UHeight, k.Notes); err != nil {
			return err
		}
	}
	for _, n := range snap.NICs {
		if err := insert("nic", n.ID,
			`INSERT INTO nics (id, host_id, name, kind, model, serial, notes)
			 VALUES (?, ?, ?, ?, ?, ?, ?)`,
			n.ID, n.HostID, n.Name, n.Kind, n.Model, n.Serial, n.Notes); err != nil {
			return err
		}
	}
	for _, p := range snap.Ports {
		if err := insert("port", p.ID,
			`INSERT INTO ports (id, owner_type, owner_id, nic_id, name, mac, mgmt_only, peer_port_id, notes)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			p.ID, p.OwnerType, p.OwnerID, p.NICID, p.Name, p.MAC, boolToInt(p.MgmtOnly), p.PeerPortID, p.Notes); err != nil {
			return err
		}
	}
	for _, rel := range snap.Relationships {
		if err := insert("relationship", rel.ID,
			`INSERT INTO relationships (id, from_type, from_id, to_type, to_id, kind)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			rel.ID, rel.FromType, rel.FromID, rel.ToType, rel.ToID, rel.Kind); err != nil {
			return err
		}
	}
	for _, tg := range snap.Tags {
		if err := insert("tag", tg.ID,
			`INSERT INTO tags (id, entity_type, entity_id, name) VALUES (?, ?, ?, ?)`,
			tg.ID, tg.EntityType, tg.EntityID, domain.NormalizeTag(tg.Name)); err != nil {
			return err
		}
	}
	for _, e := range snap.JournalEntries {
		if err := insert("journal_entry", e.ID,
			`INSERT INTO journal_entries (id, entity_type, entity_id, kind, body, created_at)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			e.ID, e.EntityType, e.EntityID, e.Kind, e.Body, e.CreatedAt); err != nil {
			return err
		}
	}
	for _, d := range snap.CustomFieldDefs {
		if err := insert("custom_field_def", d.ID,
			`INSERT INTO custom_field_definitions (id, entity_type, name, label, kind, created_at)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			d.ID, d.EntityType, d.Name, d.Label, string(d.Kind), d.CreatedAt); err != nil {
			return err
		}
	}
	for _, v := range snap.CustomFieldValues {
		if err := insert("custom_field_value", v.ID,
			`INSERT INTO custom_field_values (id, entity_type, entity_id, def_id, value)
			 VALUES (?, ?, ?, ?, ?)`,
			v.ID, v.EntityType, v.EntityID, v.DefID, v.Value); err != nil {
			return err
		}
	}

	return nil
}

// entityTables maps every domain.EntityTypes value to the table holding that
// entity, for the side tables keyed by (entity_type, entity_id).
var entityTables = map[string]string{
	"host": "hosts", "service": "services", "software": "software", "network": "networks", "domain": "domains",
	"certificate": "certificates", "backup": "backups", "automation": "automations", "hardware": "hardware",
	"subscription": "subscriptions", "account": "accounts", "site": "sites",
	"location": "locations", "rack": "racks", "contact": "contacts", "vlan": "vlans",
	"reservation": "ip_reservations", "nic": "nics", "port": "ports", "interface": "network_interfaces", "ipaddress": "ip_addresses",
}

// derivedStateTables hold state that the background jobs recompute from the
// inventory on their next pass. Import clears them: after a replacement a row
// may describe whatever entity used to have that id, and a stale "down" status
// or probe result on the new one is worse than none. Clearing never causes a
// spurious alert: liveness only notifies on a change from a known status.
var derivedStateTables = []string{"snmp_observations", "discovery_snapshots", "liveness_state", "liveness_notifications", "cert_probe_state", "notification_state", "discovery_observations"}

// reconcileSideTables brings the tables that are keyed by entity id but not
// part of a Snapshot in line with the inventory Import just wrote, inside its
// transaction:
//
//   - derived state (derivedStateTables) is cleared;
//   - attachments of an entity the snapshot no longer contains are deleted,
//     since nothing can display them any more. Attachments of an entity that
//     is still present follow its id, so restoring this instance's own export
//     keeps them.
//
// Left alone on purpose: changelog, which also records the deletion of
// entities that no longer exist; kuma_monitors, which the Kuma syncer
// reconciles itself (it deletes the monitor of a service that is gone); and
// host_agents/agent_reports, which already cascade away with the hosts rows.
func reconcileSideTables(tx *sql.Tx) error {
	for _, table := range derivedStateTables {
		if _, err := tx.Exec("DELETE FROM " + table); err != nil {
			return fmt.Errorf("clear %s: %w", table, err)
		}
	}
	for typ, table := range entityTables {
		if _, err := tx.Exec(
			`DELETE FROM attachments WHERE entity_type = ? AND entity_id NOT IN (SELECT id FROM `+table+`)`, typ,
		); err != nil {
			return fmt.Errorf("delete orphaned %s attachments: %w", typ, err)
		}
	}
	return nil
}

// dropDanglingRefs returns snap without the relationship, tag, journal and
// custom-field-value rows that point at an entity (or custom field definition)
// the snapshot does not contain, and how many it dropped. Such a row could
// never be displayed, and once inserted it would silently attach to whatever
// entity later gets that id. Entity deletes remove these rows, so a dangling
// one only comes from a hand-edited file or from an older race between a
// delete and a tag/relationship add; skipping it keeps that from failing an
// otherwise good restore. The caller's slices are not modified.
func dropDanglingRefs(snap Snapshot) (Snapshot, int) {
	ids := map[string]map[int64]bool{}
	collect := func(typ string, id int64) {
		if ids[typ] == nil {
			ids[typ] = map[int64]bool{}
		}
		ids[typ][id] = true
	}
	for _, x := range snap.Interfaces {
		collect("interface", x.ID)
	}
	for _, x := range snap.IPAddresses {
		collect("ipaddress", x.ID)
	}
	for _, x := range snap.Hosts {
		collect("host", x.ID)
	}
	for _, x := range snap.Services {
		collect("service", x.ID)
	}
	for _, x := range snap.Software {
		collect("software", x.ID)
	}
	for _, x := range snap.Networks {
		collect("network", x.ID)
	}
	for _, x := range snap.Domains {
		collect("domain", x.ID)
	}
	for _, x := range snap.Certificates {
		collect("certificate", x.ID)
	}
	for _, x := range snap.Automations {
		collect("automation", x.ID)
	}
	for _, x := range snap.Backups {
		collect("backup", x.ID)
	}
	for _, x := range snap.Hardware {
		collect("hardware", x.ID)
	}
	for _, x := range snap.Subscriptions {
		collect("subscription", x.ID)
	}
	for _, x := range snap.Accounts {
		collect("account", x.ID)
	}
	for _, x := range snap.VLANs {
		collect("vlan", x.ID)
	}
	for _, x := range snap.Reservations {
		collect("reservation", x.ID)
	}
	for _, x := range snap.Contacts {
		collect("contact", x.ID)
	}
	for _, x := range snap.Sites {
		collect("site", x.ID)
	}
	for _, x := range snap.Locations {
		collect("location", x.ID)
	}
	for _, x := range snap.Racks {
		collect("rack", x.ID)
	}
	for _, x := range snap.NICs {
		collect("nic", x.ID)
	}
	for _, x := range snap.Ports {
		collect("port", x.ID)
	}
	has := func(typ string, id int64) bool { return ids[typ][id] }
	defs := map[int64]string{} // custom field definition id -> its entity type
	for _, d := range snap.CustomFieldDefs {
		defs[d.ID] = d.EntityType
	}

	skipped := 0
	snap.Relationships = keep(snap.Relationships, &skipped, func(r domain.Relationship) bool {
		return has(r.FromType, r.FromID) && has(r.ToType, r.ToID)
	})
	snap.Tags = keep(snap.Tags, &skipped, func(t domain.Tag) bool { return has(t.EntityType, t.EntityID) })
	snap.JournalEntries = keep(snap.JournalEntries, &skipped, func(e domain.JournalEntry) bool {
		return has(e.EntityType, e.EntityID)
	})
	snap.CustomFieldValues = keep(snap.CustomFieldValues, &skipped, func(v domain.CustomFieldValueRow) bool {
		defType, ok := defs[v.DefID]
		return ok && defType == v.EntityType && has(v.EntityType, v.EntityID)
	})
	return snap, skipped
}

// pairPortLinks returns a copy of ports in which every link is stored on both
// ends, as PortRepo keeps it. A link to a port the snapshot does not contain is
// cleared and counted, like other dangling references. A link recorded on one
// end only (a hand-written file) is completed on the other. Two ports naming
// the same peer contradict each other and fail the import.
func pairPortLinks(ports []domain.Port) ([]domain.Port, int, error) {
	out := append([]domain.Port(nil), ports...)
	index := make(map[int64]int, len(out))
	for i, p := range out {
		index[p.ID] = i
	}
	cleared := 0
	// Clear every missing target before completing reciprocal links. Otherwise
	// A -> B with B -> missing succeeds only when B happens to appear first.
	for i := range out {
		p := &out[i]
		if p.PeerPortID == 0 {
			continue
		}
		if _, ok := index[p.PeerPortID]; !ok {
			p.PeerPortID = 0
			cleared++
		}
	}
	for i := range out {
		p := &out[i]
		if p.PeerPortID == 0 {
			continue
		}
		j := index[p.PeerPortID]
		peer := &out[j]
		switch peer.PeerPortID {
		case p.ID:
		case 0:
			peer.PeerPortID = p.ID
		default:
			return nil, 0, fmt.Errorf("port %d: its peer, port %d, is connected to port %d", p.ID, peer.ID, peer.PeerPortID)
		}
	}
	return out, cleared, nil
}

// checkPortNICs applies PortRepo's NIC rule to a snapshot. It returns ports
// with every attribution to a NIC the file does not contain cleared (and
// counted), and fails on a port attributed to another host's NIC. ports must
// already be a copy the caller owns.
func checkPortNICs(ports []domain.Port, nics []domain.NIC) ([]domain.Port, int, error) {
	hostOf := make(map[int64]int64, len(nics))
	for _, n := range nics {
		hostOf[n.ID] = n.HostID
	}
	cleared := 0
	for i := range ports {
		p := &ports[i]
		if p.NICID == 0 {
			continue
		}
		host, ok := hostOf[p.NICID]
		if !ok {
			p.NICID = 0
			cleared++
			continue
		}
		if host != p.OwnerID {
			return nil, 0, fmt.Errorf("port %d: NIC %d belongs to host %d, not host %d", p.ID, p.NICID, host, p.OwnerID)
		}
	}
	return ports, cleared, nil
}

// keep returns a new slice of the items ok accepts, adding the number it
// rejected to *dropped.
func keep[T any](items []T, dropped *int, ok func(T) bool) []T {
	out := make([]T, 0, len(items))
	for _, it := range items {
		if ok(it) {
			out = append(out, it)
		} else {
			*dropped++
		}
	}
	return out
}

// validateAll validates every item, returning the first failure tagged with the
// entity label and id. id extracts the record id for the error message.
func validateAll[T interface{ Validate() error }](label string, items []T, id func(T) int64) error {
	seen := make(map[int64]bool, len(items))
	for _, it := range items {
		recordID := id(it)
		if recordID <= 0 {
			return fmt.Errorf("%s: id must be positive, got %d", label, recordID)
		}
		if seen[recordID] {
			return fmt.Errorf("%s: duplicate id %d", label, recordID)
		}
		seen[recordID] = true
		if err := it.Validate(); err != nil {
			return fmt.Errorf("%s %d: %w", label, id(it), err)
		}
	}
	return nil
}

// validateHostTypes keeps imports portable and ensures integrations always
// have their built-in keys, even when their display labels were renamed.
func validateHostTypes(snap Snapshot) error {
	names := map[string]bool{}
	for _, t := range snap.HostTypes {
		if err := t.Validate(); err != nil {
			return fmt.Errorf("host type %q: %w", t.Name, err)
		}
		if names[t.Name] {
			return fmt.Errorf("duplicate host type %q", t.Name)
		}
		names[t.Name] = true
	}
	for _, name := range domain.HostTypes {
		if !names[name] {
			return fmt.Errorf("missing built-in host type %q", name)
		}
	}
	for _, h := range snap.Hosts {
		if !names[h.Type] {
			return fmt.Errorf("host %d: unknown host type %q", h.ID, h.Type)
		}
	}
	return nil
}

// validateDiscoveryBindings rejects broken identity metadata instead of silently
// dropping it and causing an imported resource to be duplicated on discovery.
func validateDiscoveryBindings(snap Snapshot) error {
	targets := map[string]map[int64]bool{"host": {}, "service": {}}
	for _, h := range snap.Hosts {
		targets["host"][h.ID] = true
	}
	for _, s := range snap.Services {
		targets["service"][s.ID] = true
	}
	type key struct{ source, externalID string }
	seen := map[key]bool{}
	for _, b := range snap.DiscoveryBindings {
		if err := b.Validate(); err != nil {
			return fmt.Errorf("discovery binding: %w", err)
		}
		k := key{b.Source, b.ExternalID}
		if seen[k] {
			return fmt.Errorf("duplicate discovery identity in source %q", b.Source)
		}
		seen[k] = true
		if !targets[b.EntityType][b.EntityID] {
			return fmt.Errorf("discovery binding points to missing %s %d", b.EntityType, b.EntityID)
		}
	}
	return nil
}

// Missing references remain soft (and visibly repairable), but present records
// must agree about port ownership. The same rule applies to ordinary writes.
func validateStructuredNetwork(snap Snapshot) error {
	ports := map[int64]domain.Port{}
	for _, p := range snap.Ports {
		ports[p.ID] = p
	}
	for _, v := range snap.Interfaces {
		if p, ok := ports[v.PortID]; ok && (p.OwnerType != v.OwnerType || p.OwnerID != v.OwnerID) {
			return fmt.Errorf("interface %d: port belongs to another owner", v.ID)
		}
	}
	return validateUniqueImportKeys("interface", snap.Interfaces, func(v domain.NetworkInterface) int64 { return v.ID }, func(v domain.NetworkInterface) string { return fmt.Sprintf("%s:%d:%s", v.OwnerType, v.OwnerID, v.Name) })
}
