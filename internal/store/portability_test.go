package store

import (
	"database/sql"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Dealisto/almanaut/internal/domain"
	"go.yaml.in/yaml/v3"
)

func newTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	if err := Migrate(db, dbPath); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return db
}

func TestExportImportRoundTripsVLANs(t *testing.T) {
	db := newTestDB(t)
	vid, _ := NewVLANRepo(db).Create(domain.VLAN{Name: "mgmt", VID: 10})
	if _, err := NewNetworkRepo(db).Create(domain.Network{Name: "lan", CIDR: "10.0.0.0/24", VLANID: vid}); err != nil {
		t.Fatal(err)
	}
	snap, err := Export(db)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if len(snap.VLANs) != 1 {
		t.Fatalf("snapshot missing vlan: %+v", snap.VLANs)
	}
	db2 := newTestDB(t)
	if err := Import(db2, snap); err != nil {
		t.Fatalf("import: %v", err)
	}
	nets, _ := NewNetworkRepo(db2).List()
	if len(nets) != 1 || nets[0].VLANID != vid {
		t.Fatalf("network vlan_id not restored: %+v", nets)
	}
	vlans, _ := NewVLANRepo(db2).List()
	if len(vlans) != 1 || vlans[0].VID != 10 {
		t.Fatalf("vlan not restored: %+v", vlans)
	}
}

func TestExportEmptyMarshalsEmptyLists(t *testing.T) {
	db := newTestDB(t)
	snap, err := Export(db)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if snap.Version != snapshotVersion {
		t.Errorf("Version = %d, want %d", snap.Version, snapshotVersion)
	}
	out, err := yaml.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, key := range []string{"hosts: []", "services: []", "networks: []", "domains: []", "certificates: []", "backups: []", "relationships: []", "tags: []"} {
		if !strings.Contains(string(out), key) {
			t.Errorf("empty inventory: want %q (not null) in:\n%s", key, out)
		}
	}
}

func TestTagRepoListAll(t *testing.T) {
	db := newTestDB(t)
	tags := NewTagRepo(db)
	if err := tags.Add(domain.Tag{EntityType: "host", EntityID: 1, Name: "a"}); err != nil {
		t.Fatal(err)
	}
	if err := tags.Add(domain.Tag{EntityType: "service", EntityID: 1, Name: "b"}); err != nil {
		t.Fatal(err)
	}
	all, err := tags.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("got %d tags, want 2", len(all))
	}
}

func TestImportRoundTrip(t *testing.T) {
	db := newTestDB(t)
	// Seed via repos so ids are assigned, then snapshot.
	hostID, err := NewHostRepo(db).Create(domain.Host{Name: "proxmox", Type: "physical", IPs: []string{"10.0.0.5"}, Notes: "# run", CheckAddress: "10.0.0.5:22"})
	if err != nil {
		t.Fatal(err)
	}
	serviceID, err := NewServiceRepo(db).Create(domain.Service{Name: "jellyfin", Kind: "container", CheckAddress: "jellyfin.lan:8096"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewRelationshipRepo(db).Create(domain.Relationship{FromType: "service", FromID: 1, ToType: "host", ToID: hostID, Kind: "runs on"}); err != nil {
		t.Fatal(err)
	}
	if err := NewTagRepo(db).Add(domain.Tag{EntityType: "host", EntityID: hostID, Name: "critical"}); err != nil {
		t.Fatal(err)
	}
	hwID, err := NewHardwareRepo(db).Create(domain.Hardware{Name: "switch01", Kind: "switch"})
	if err != nil {
		t.Fatal(err)
	}
	nicID, err := NewNICRepo(db).Create(domain.NIC{HostID: hostID, Name: "onboard", Kind: "onboard"})
	if err != nil {
		t.Fatal(err)
	}
	swPortID, err := NewPortRepo(db).Create(domain.Port{OwnerType: "hardware", OwnerID: hwID, Name: "Port 1"})
	if err != nil {
		t.Fatal(err)
	}
	hostPortID, err := NewPortRepo(db).Create(domain.Port{OwnerType: "host", OwnerID: hostID, NICID: nicID, Name: "eth0", PeerPortID: swPortID})
	if err != nil {
		t.Fatal(err)
	}
	// Side data on a NIC and a port must survive import like any other
	// entity's, not be dropped as dangling.
	if err := NewTagRepo(db).Add(domain.Tag{EntityType: "nic", EntityID: nicID, Name: "10g"}); err != nil {
		t.Fatal(err)
	}
	if err := NewTagRepo(db).Add(domain.Tag{EntityType: "port", EntityID: swPortID, Name: "uplink"}); err != nil {
		t.Fatal(err)
	}
	first, err := Export(db)
	if err != nil {
		t.Fatal(err)
	}

	// Import into a different, fresh DB and re-export.
	db2 := newTestDB(t)
	if err := Import(db2, first); err != nil {
		t.Fatalf("Import: %v", err)
	}
	second, err := Export(db2)
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Tags) != len(first.Tags) {
		t.Errorf("import dropped tags: exported %d, re-exported %d", len(first.Tags), len(second.Tags))
	}
	if !reflect.DeepEqual(first, second) {
		t.Errorf("round-trip mismatch:\n first=%+v\nsecond=%+v", first, second)
	}
	// id preserved
	h, err := NewHostRepo(db2).Get(hostID)
	if err != nil || h.Name != "proxmox" {
		t.Errorf("host id %d not preserved: %+v err=%v", hostID, h, err)
	}
	if h.CheckAddress != "10.0.0.5:22" {
		t.Errorf("host CheckAddress = %q, want %q", h.CheckAddress, "10.0.0.5:22")
	}
	svc, err := NewServiceRepo(db2).Get(serviceID)
	if err != nil {
		t.Fatalf("get service: %v", err)
	}
	if svc.CheckAddress != "jellyfin.lan:8096" {
		t.Errorf("service CheckAddress = %q, want %q", svc.CheckAddress, "jellyfin.lan:8096")
	}
	nic, err := NewNICRepo(db2).Get(nicID)
	if err != nil || nic.HostID != hostID {
		t.Errorf("nic id %d not preserved: %+v err=%v", nicID, nic, err)
	}
	hp, err := NewPortRepo(db2).Get(hostPortID)
	if err != nil {
		t.Fatalf("get host port: %v", err)
	}
	if hp.NICID != nicID || hp.PeerPortID != swPortID {
		t.Errorf("port references not restored: %+v", hp)
	}
	if hp.PeerLabel != "switch01 / Port 1" {
		t.Errorf("peer not resolved after import: %q", hp.PeerLabel)
	}
}

func TestImportInvalidRollsBack(t *testing.T) {
	db := newTestDB(t)
	if _, err := NewHostRepo(db).Create(domain.Host{Name: "keep", Type: "vm"}); err != nil {
		t.Fatal(err)
	}
	// A snapshot with one invalid relationship (bad type) must abort before deleting.
	bad := Snapshot{
		Version: 1,
		Hosts:   []domain.Host{{ID: 1, Name: "new", Type: "vm"}},
		Relationships: []domain.Relationship{
			{ID: 1, FromType: "bogus", FromID: 1, ToType: "host", ToID: 1, Kind: "runs on"},
		},
	}
	if err := Import(db, bad); err == nil {
		t.Fatal("expected import to fail on invalid relationship")
	}
	// pre-existing data untouched
	hosts, err := NewHostRepo(db).List()
	if err != nil {
		t.Fatal(err)
	}
	if len(hosts) != 1 || hosts[0].Name != "keep" {
		t.Errorf("existing data was modified: %+v", hosts)
	}
}

func TestPortabilitySubscriptionRoundTrip(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()
	if err := Migrate(db, dbPath); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	if _, err := NewSubscriptionRepo(db).Create(domain.Subscription{
		Name: "Hetzner VPS", Kind: "vps", Amount: "12.99", Currency: "EUR",
		BillingCycle: "monthly", RenewalDate: "2027-01-15", AutoRenew: true,
	}); err != nil {
		t.Fatalf("seed subscription: %v", err)
	}

	snap, err := Export(db)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if len(snap.Subscriptions) != 1 || snap.Subscriptions[0].Name != "Hetzner VPS" {
		t.Fatalf("export subscriptions = %+v", snap.Subscriptions)
	}

	if err := Import(db, snap); err != nil {
		t.Fatalf("Import: %v", err)
	}
	list, err := NewSubscriptionRepo(db).List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 || list[0].Amount != "12.99" || !list[0].AutoRenew {
		t.Fatalf("after import: %+v", list)
	}
}

func TestPortabilityAccountRoundTrip(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()
	if err := Migrate(db, dbPath); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	acc := domain.Account{
		Name: "Grafana admin", Kind: "admin", Username: "admin",
		PasswordManager: "Bitwarden", SecretRef: "Homelab > Grafana",
		URL: "https://grafana.lan", Status: "active", Notes: "shared",
	}
	id, err := NewAccountRepo(db).Create(acc)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	snap, err := Export(db)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if len(snap.Accounts) != 1 || snap.Accounts[0].Name != "Grafana admin" {
		t.Fatalf("export accounts = %+v", snap.Accounts)
	}

	if err := Import(db, snap); err != nil {
		t.Fatalf("Import: %v", err)
	}

	got, err := NewAccountRepo(db).Get(id)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	acc.ID = id
	if got != acc {
		t.Errorf("round-trip mismatch:\n got  %+v\n want %+v", got, acc)
	}
}

func TestJournalRoundTripsAndImportLogsOneEvent(t *testing.T) {
	db := newTestDB(t)
	if _, err := NewHostRepo(db).Create(domain.Host{Name: "nas", Type: "physical"}); err != nil {
		t.Fatal(err)
	}
	if _, err := NewJournalRepo(db).Create(domain.JournalEntry{
		EntityType: "host", EntityID: 1, Kind: domain.JournalInfo, Body: "note", CreatedAt: "2026-07-01T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}

	snap, err := Export(db)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.JournalEntries) != 1 || snap.JournalEntries[0].Body != "note" {
		t.Fatalf("journal not exported: %+v", snap.JournalEntries)
	}

	dst := newTestDB(t)
	if err := Import(dst, snap); err != nil {
		t.Fatal(err)
	}
	entries, err := NewJournalRepo(dst).ListForEntity("host", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Body != "note" {
		t.Fatalf("journal not imported: %+v", entries)
	}
	events, err := NewChangelogRepo(dst).ListRecent(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Action != domain.ActionImport {
		t.Fatalf("import should log exactly one import event, got %+v", events)
	}
}

func TestExportImportRoundTripsRacks(t *testing.T) {
	db := newTestDB(t)
	sid, _ := NewSiteRepo(db).Create(domain.Site{Name: "HQ"})
	lid, _ := NewLocationRepo(db).Create(domain.Location{Name: "Room", SiteID: sid})
	if _, err := NewRackRepo(db).Create(domain.Rack{Name: "R1", LocationID: lid, UHeight: 24}); err != nil {
		t.Fatal(err)
	}
	snap, err := Export(db)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if len(snap.Sites) != 1 || len(snap.Locations) != 1 || len(snap.Racks) != 1 {
		t.Fatalf("snapshot missing rack entities: %+v", snap)
	}

	db2 := newTestDB(t)
	if err := Import(db2, snap); err != nil {
		t.Fatalf("import: %v", err)
	}
	racks, _ := NewRackRepo(db2).List()
	if len(racks) != 1 || racks[0].UHeight != 24 || racks[0].LocationID != lid {
		t.Fatalf("rack not restored: %+v", racks)
	}
}

func TestPortabilityHardwareRoundTrip(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()
	if err := Migrate(db, dbPath); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	if _, err := NewHardwareRepo(db).Create(domain.Hardware{
		Name: "core-switch", Kind: "switch", WarrantyEnd: "2029-09-09",
	}); err != nil {
		t.Fatalf("seed hardware: %v", err)
	}

	snap, err := Export(db)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if len(snap.Hardware) != 1 || snap.Hardware[0].Name != "core-switch" {
		t.Fatalf("export hardware = %+v", snap.Hardware)
	}

	if err := Import(db, snap); err != nil {
		t.Fatalf("Import: %v", err)
	}
	list, err := NewHardwareRepo(db).List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 || list[0].Name != "core-switch" || list[0].WarrantyEnd != "2029-09-09" {
		t.Fatalf("after import: %+v", list)
	}
}

func TestExportImportRoundTripsRackOccupancy(t *testing.T) {
	db := newTestDB(t)
	if _, err := NewHostRepo(db).Create(domain.Host{Name: "srv", Type: "physical", RackID: 2, RackPosition: 8, UHeight: 2}); err != nil {
		t.Fatal(err)
	}
	if _, err := NewHardwareRepo(db).Create(domain.Hardware{Name: "sw", RackID: 2, RackPosition: 1, UHeight: 1}); err != nil {
		t.Fatal(err)
	}
	snap, err := Export(db)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	db2 := newTestDB(t)
	if err := Import(db2, snap); err != nil {
		t.Fatalf("import: %v", err)
	}
	hosts, _ := NewHostRepo(db2).List()
	if len(hosts) != 1 || hosts[0].RackID != 2 || hosts[0].RackPosition != 8 || hosts[0].UHeight != 2 {
		t.Fatalf("host occupancy not restored: %+v", hosts)
	}
	hw, _ := NewHardwareRepo(db2).List()
	if len(hw) != 1 || hw[0].RackID != 2 || hw[0].RackPosition != 1 {
		t.Fatalf("hardware occupancy not restored: %+v", hw)
	}
}

func TestExportImportRoundTripsContacts(t *testing.T) {
	db := newTestDB(t)
	if _, err := NewContactRepo(db).Create(domain.Contact{Name: "Ada", Email: "ada@x.io", Role: "admin"}); err != nil {
		t.Fatal(err)
	}
	snap, err := Export(db)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if len(snap.Contacts) != 1 {
		t.Fatalf("snapshot missing contact: %+v", snap.Contacts)
	}
	db2 := newTestDB(t)
	if err := Import(db2, snap); err != nil {
		t.Fatalf("import: %v", err)
	}
	got, _ := NewContactRepo(db2).List()
	if len(got) != 1 || got[0].Name != "Ada" || got[0].Role != "admin" {
		t.Fatalf("contact not restored: %+v", got)
	}
}

func TestExportImportRoundTripsReservations(t *testing.T) {
	db := newTestDB(t)
	if _, err := NewReservationRepo(db).Create(domain.Reservation{NetworkID: 2, Name: "dhcp", StartIP: "10.0.0.10", EndIP: "10.0.0.50"}); err != nil {
		t.Fatal(err)
	}
	snap, err := Export(db)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if len(snap.Reservations) != 1 {
		t.Fatalf("snapshot missing reservation: %+v", snap.Reservations)
	}
	db2 := newTestDB(t)
	if err := Import(db2, snap); err != nil {
		t.Fatalf("import: %v", err)
	}
	got, _ := NewReservationRepo(db2).List()
	if len(got) != 1 || got[0].NetworkID != 2 || got[0].StartIP != "10.0.0.10" || got[0].EndIP != "10.0.0.50" {
		t.Fatalf("reservation not restored: %+v", got)
	}
}

func TestExportImportRoundTripsCertificateProbeTarget(t *testing.T) {
	db := newTestDB(t)
	if _, err := NewCertificateRepo(db).Create(domain.Certificate{
		Subject: "example.com", ExpiresOn: "2027-01-01", ProbeTarget: "example.com:443",
	}); err != nil {
		t.Fatal(err)
	}
	first, err := Export(db)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if len(first.Certificates) != 1 || first.Certificates[0].ProbeTarget != "example.com:443" {
		t.Fatalf("snapshot missing certificate probe_target: %+v", first.Certificates)
	}

	db2 := newTestDB(t)
	if err := Import(db2, first); err != nil {
		t.Fatalf("import: %v", err)
	}
	second, err := Export(db2)
	if err != nil {
		t.Fatalf("re-export: %v", err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("snapshot mismatch after round-trip:\nfirst:  %+v\nsecond: %+v", first, second)
	}

	got, err := NewCertificateRepo(db2).Get(first.Certificates[0].ID)
	if err != nil {
		t.Fatalf("get after import: %v", err)
	}
	if got.ProbeTarget != "example.com:443" {
		t.Fatalf("probe_target not restored: %q", got.ProbeTarget)
	}
}

func TestExportImportRoundTripsCustomFields(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "src.db")
	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()
	if err := Migrate(db, dbPath); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	// a host to attach a value to, a definition, and a value
	if _, err := NewHostRepo(db).Create(domain.Host{Name: "nas", Type: "physical"}); err != nil {
		t.Fatalf("create host: %v", err)
	}
	cf := NewCustomFieldRepo(db)
	defID, err := cf.CreateDef(domain.CustomFieldDef{EntityType: "host", Name: "asset_tag", Label: "Asset tag", Kind: domain.KindText, CreatedAt: "2026-07-08T00:00:00Z"})
	if err != nil {
		t.Fatalf("CreateDef: %v", err)
	}
	if err := cf.SetForEntity("host", 1, map[int64]string{defID: "ABC-1"}); err != nil {
		t.Fatalf("SetForEntity: %v", err)
	}

	snap, err := Export(db)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if len(snap.CustomFieldDefs) != 1 || len(snap.CustomFieldValues) != 1 {
		t.Fatalf("snapshot missing cf: defs=%d values=%d", len(snap.CustomFieldDefs), len(snap.CustomFieldValues))
	}

	// import into a fresh db and read back
	dstPath := filepath.Join(t.TempDir(), "dst.db")
	dst, err := Open(dstPath)
	if err != nil {
		t.Fatalf("Open dst: %v", err)
	}
	defer dst.Close()
	if err := Migrate(dst, dstPath); err != nil {
		t.Fatalf("Migrate dst: %v", err)
	}
	if err := Import(dst, snap); err != nil {
		t.Fatalf("Import: %v", err)
	}
	defs, _ := NewCustomFieldRepo(dst).ListDefs("host")
	if len(defs) != 1 || defs[0].Name != "asset_tag" {
		t.Fatalf("defs not restored: %+v", defs)
	}
	vals, _ := NewCustomFieldRepo(dst).ListForEntity("host", 1)
	if len(vals) != 1 || vals[0].Value != "ABC-1" {
		t.Fatalf("values not restored: %+v", vals)
	}
}

func TestPairPortLinks(t *testing.T) {
	ports := []domain.Port{
		{ID: 1, Name: "a", PeerPortID: 2}, // one-sided: completed on 2
		{ID: 2, Name: "b"},
		{ID: 3, Name: "c", PeerPortID: 99}, // peer not in the file: cleared
		{ID: 4, Name: "d", PeerPortID: 5},  // already paired
		{ID: 5, Name: "e", PeerPortID: 4},
	}
	got, cleared, err := pairPortLinks(ports)
	if err != nil {
		t.Fatalf("pairPortLinks: %v", err)
	}
	if cleared != 1 {
		t.Errorf("cleared = %d, want 1", cleared)
	}
	want := map[int64]int64{1: 2, 2: 1, 3: 0, 4: 5, 5: 4}
	for _, p := range got {
		if p.PeerPortID != want[p.ID] {
			t.Errorf("port %d peer = %d, want %d", p.ID, p.PeerPortID, want[p.ID])
		}
	}
	if ports[1].PeerPortID != 0 || ports[2].PeerPortID != 99 {
		t.Error("pairPortLinks must not modify the caller's slice")
	}

	// Two ports claiming the same peer cannot both be right.
	if _, _, err := pairPortLinks([]domain.Port{
		{ID: 1, PeerPortID: 3}, {ID: 2, PeerPortID: 3}, {ID: 3},
	}); err == nil {
		t.Fatal("two ports naming one peer should fail")
	}
}

func TestCheckPortNICs(t *testing.T) {
	nics := []domain.NIC{{ID: 1, HostID: 10, Name: "onboard", Kind: "onboard"}}
	got, cleared, err := checkPortNICs([]domain.Port{
		{ID: 1, OwnerType: "host", OwnerID: 10, NICID: 1},
		{ID: 2, OwnerType: "host", OwnerID: 10, NICID: 7}, // NIC not in the file
	}, nics)
	if err != nil {
		t.Fatalf("checkPortNICs: %v", err)
	}
	if cleared != 1 || got[0].NICID != 1 || got[1].NICID != 0 {
		t.Fatalf("got %+v, cleared %d", got, cleared)
	}
	if _, _, err := checkPortNICs([]domain.Port{{ID: 3, OwnerType: "host", OwnerID: 11, NICID: 1}}, nics); err == nil {
		t.Fatal("a port on another host's NIC should fail the import")
	}
}
