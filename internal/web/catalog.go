package web

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"

	"github.com/Dealisto/almanaut/internal/domain"
	"github.com/Dealisto/almanaut/internal/store"
)

// entityRepos bundles the entity repositories that the dashboard and
// search handlers read directly — they need entity-specific fields the
// relationship-option list does not expose.
type entityRepos struct {
	interfaces    *store.InterfaceRepo
	addresses     *store.IPAddressRepo
	hosts         *store.HostRepo
	services      *store.ServiceRepo
	software      *store.SoftwareRepo
	networks      *store.NetworkRepo
	domains       *store.DomainRepo
	certificates  *store.CertificateRepo
	backups       *store.BackupRepo
	automations   *store.AutomationRepo
	hardware      *store.HardwareRepo
	subscriptions *store.SubscriptionRepo
	accounts      *store.AccountRepo
	vlans         *store.VLANRepo
	reservations  *store.ReservationRepo
	contacts      *store.ContactRepo
	sites         *store.SiteRepo
	locations     *store.LocationRepo
	racks         *store.RackRepo
	nics          *store.NICRepo
	ports         *store.PortRepo
}

// entityOption is one selectable entity in a relationship dropdown.
type entityOption struct {
	Value string // "type:id"
	Label string // "host: proxmox"
	Type  string
	ID    int64
}

// entityCatalog resolves (type,id) references to human labels by aggregating
// every registered entity resource.
type entityCatalog struct {
	db        *sql.DB
	resources []mountable
}

func entityOptionOf(typ string, id int64, name string) entityOption {
	return entityOption{
		Value: fmt.Sprintf("%s:%d", typ, id),
		Label: fmt.Sprintf("%s: %s", typ, name),
		Type:  typ,
		ID:    id,
	}
}

// options returns every entity across all registered types as selectable options.
func (c entityCatalog) options() ([]entityOption, error) {
	return c.optionsContext(context.Background())
}

// optionsContext reads only IDs and labels, preserving catalog and repository
// order. Composite labels share a read-only snapshot with their owners.
func (c entityCatalog) optionsContext(ctx context.Context) ([]entityOption, error) {
	if len(c.resources) == 0 {
		return nil, nil
	}
	tx, err := c.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var opts []entityOption
	for _, rs := range c.resources {
		got, err := store.InventoryOptions(ctx, tx, rs.querySpec())
		if err != nil {
			return nil, err
		}
		for _, item := range got {
			opts = append(opts, entityOptionOf(rs.singular(), item.ID, item.Label))
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return opts, nil
}

// labelsFor resolves supplied references in bounded queries using catalog SQL labels.
// Unknown types and deleted entities are absent, preserving labelOrFallback.
func (c entityCatalog) labelsFor(ctx context.Context, tx *sql.Tx, refs []domain.EntityRef) (map[string]string, error) {
	byType := make(map[string][]int64)
	for _, ref := range refs {
		byType[ref.Type] = append(byType[ref.Type], ref.ID)
	}
	labels := make(map[string]string)
	for _, rs := range c.resources {
		ids := byType[rs.singular()]
		if len(ids) == 0 {
			continue
		}
		names, err := store.InventoryLabels(ctx, tx, rs.querySpec(), ids)
		if err != nil {
			return nil, err
		}
		for id, name := range names {
			option := entityOptionOf(rs.singular(), id, name)
			labels[option.Value] = option.Label
		}
	}
	return labels, nil
}

// path resolves an entity reference to its canonical detail URL (e.g. "/hosts/1").
// It looks the singular type up in the catalog and uses that resource's route
// base rather than pluralizing the type, so an irregular base resolves correctly
// — "hardware" lives at /hardware, not the "/hardwares" that "type+s" produces.
func (c entityCatalog) path(typ string, id int64) string {
	for _, rs := range c.resources {
		if rs.singular() == typ {
			return fmt.Sprintf("%s/%d", rs.basePath(), id)
		}
	}
	return fmt.Sprintf("/%ss/%d", typ, id)
}

// labelMap builds a lookup from each option's "type:id" value to its label,
// used to resolve relationship endpoints and tagged entities to human names.
func labelMap(opts []entityOption) map[string]string {
	labels := make(map[string]string, len(opts))
	for _, o := range opts {
		labels[o.Value] = o.Label
	}
	return labels
}

// parseRef splits a "type:id" reference string.
func parseRef(s string) (string, int64, error) {
	parts := strings.SplitN(s, ":", 2)
	if len(parts) != 2 || parts[0] == "" {
		return "", 0, fmt.Errorf("invalid entity reference %q", s)
	}
	id, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return "", 0, fmt.Errorf("invalid entity reference %q", s)
	}
	return parts[0], id, nil
}

// labelOrFallback resolves (typ,id) to a label, or a "(deleted)" placeholder
// when the entity no longer exists.
func labelOrFallback(labels map[string]string, typ string, id int64) string {
	key := fmt.Sprintf("%s:%d", typ, id)
	if l, ok := labels[key]; ok {
		return l
	}
	return key + " (deleted)"
}

// existsTx returns store.ErrNotFound unless the (typ, id) entity exists,
// reading on tx; see resource.existsTx. An unregistered type is not found.
func (c entityCatalog) existsTx(tx *sql.Tx, typ string, id int64) error {
	rs, ok := c.resource(typ)
	if !ok {
		return fmt.Errorf("%s %d: %w", typ, id, store.ErrNotFound)
	}
	return rs.existsTx(tx, id)
}

// resource returns the registered resource for a singular type key.
func (c entityCatalog) resource(sing string) (mountable, bool) {
	for _, rs := range c.resources {
		if rs.singular() == sing {
			return rs, true
		}
	}
	return nil, false
}

// importType is one selectable entity type in the CSV import dropdown.
type importType struct {
	Value string // singular type key, e.g. "host"
	Label string // list title, e.g. "Hosts"
}

// importTypes lists every registered type for the CSV import type picker.
func (c entityCatalog) importTypes() []importType {
	out := make([]importType, 0, len(c.resources))
	for _, rs := range c.resources {
		out = append(out, importType{Value: rs.singular(), Label: rs.searchHeading()})
	}
	return out
}
