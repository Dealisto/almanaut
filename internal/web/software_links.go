package web

import (
	"cmp"
	"database/sql"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/Dealisto/almanaut/internal/domain"
	"github.com/Dealisto/almanaut/internal/store"
)

func softwareUsage(repo *store.SoftwareRepo) func(*sql.Tx, []int64) (map[int64]string, error) {
	return func(tx *sql.Tx, ids []int64) (map[int64]string, error) {
		counts, err := repo.WithTx(tx).Usage(ids)
		if err != nil {
			return nil, err
		}
		labels := make(map[int64]string, len(ids))
		for _, id := range ids {
			n := counts[id]
			labels[id] = fmt.Sprintf("%d %s, %d %s", n.Hosts, pluralize("host", n.Hosts), n.Services, pluralize("service", n.Services))
		}
		return labels, nil
	}
}

type softwareChoice struct {
	store.InventoryOption
	Checked bool
}

type softwareGroup struct {
	Legend, Field string
	Choices       []softwareChoice
}

// Keep every matching edge ID. Duplicate edges represent one checkbox, and
// unchecking it must remove all copies without rewriting unrelated edges.
type softwareLinks map[domain.EntityRef][]int64

func currentSoftwareLinks(repo *store.RelationshipRepo, id int64) (softwareLinks, string, error) {
	links := make(softwareLinks)
	if id == 0 {
		return links, "", nil
	}
	rows, err := repo.ListForEntity("software", id)
	if err != nil {
		return nil, "", err
	}
	var ids []string
	for _, r := range rows {
		var ref domain.EntityRef
		switch {
		case r.FromType == "software" && r.Kind == "runs on" && r.ToType == "host":
			ref = domain.EntityRef{Type: "host", ID: r.ToID}
		case r.ToType == "software" && r.Kind == "depends on" && r.FromType == "service":
			ref = domain.EntityRef{Type: "service", ID: r.FromID}
		default:
			continue
		}
		links[ref] = append(links[ref], r.ID)
		ids = append(ids, strconv.FormatInt(r.ID, 10))
	}
	return links, strings.Join(ids, ","), nil
}

func selectedSoftwareLinks(form url.Values) (softwareLinks, error) {
	links := make(softwareLinks)
	var invalid error
	for _, typ := range []string{"host", "service"} {
		for _, raw := range form[typ+"_ids"] {
			id, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || id <= 0 {
				invalid = &store.ConstraintError{Reason: "invalid " + typ + " selection"}
				continue
			}
			links[domain.EntityRef{Type: typ, ID: id}] = nil
		}
	}
	return links, invalid
}

// HTML implicit submission does not identify the focused input. Without
// scripts, a changed search takes precedence and the response keeps the draft.
func filterLinkChoices(req *http.Request) bool {
	form := req.PostForm
	return form.Has("filter_links") || (form.Has("implicit_links") && form.Get("link_search") != form.Get("applied_search"))
}

func softwareFormExtras(req *http.Request, d handlerDeps, id int64) (map[string]any, error) {
	tx, err := d.db.BeginTx(req.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	links, snapshot, err := currentSoftwareLinks(d.rels.WithTx(tx), id)
	if err != nil {
		return nil, err
	}
	stale := req.PostForm.Has("software_links") && snapshot != req.PostForm.Get("software_links")
	if req.PostForm.Has("software_links") {
		links, _ = selectedSoftwareLinks(req.PostForm)
		snapshot = req.PostForm.Get("software_links")
	}
	search := strings.TrimSpace(req.PostForm.Get("link_search"))
	match := strings.ToLower(search)
	searchable := search != ""
	var groups []softwareGroup
	for _, typ := range []string{"host", "service"} {
		resource, ok := d.cat.resource(typ)
		if !ok {
			return nil, fmt.Errorf("missing %s catalog entry", typ)
		}
		options, err := store.InventoryOptions(req.Context(), tx, resource.querySpec())
		if err != nil {
			return nil, err
		}
		searchable = searchable || len(options) > 12
		group := softwareGroup{Legend: softwareLinkField(typ), Field: typ + "_ids"}
		for _, option := range options {
			_, checked := links[domain.EntityRef{Type: typ, ID: option.ID}]
			if checked || strings.Contains(strings.ToLower(option.Label), match) {
				group.Choices = append(group.Choices, softwareChoice{option, checked})
			}
		}
		groups = append(groups, group)
	}
	return map[string]any{
		"Groups": groups, "Snapshot": snapshot, "Search": search, "Searchable": searchable,
		"Filtered": filterLinkChoices(req), "Stale": stale,
	}, tx.Commit()
}

func softwareLinkField(typ string) string {
	if typ == "host" {
		return "Installed on"
	}
	return "Used by"
}

func saveSoftwareLinks(req *http.Request, tx *sql.Tx, d handlerDeps, item domain.Software) error {
	// Legacy forms and record-only clients have no selection to reconcile.
	if !req.PostForm.Has("software_links") {
		if req.PostForm.Has("host_ids") || req.PostForm.Has("service_ids") {
			return &store.ConstraintError{Reason: "Missing software link state. Review your selections before saving."}
		}
		return nil
	}
	desired, err := selectedSoftwareLinks(req.PostForm)
	if err != nil {
		return err
	}
	repo := d.rels.WithTx(tx)
	current, snapshot, err := currentSoftwareLinks(repo, item.ID)
	if err != nil {
		return err
	}
	if snapshot != req.PostForm.Get("software_links") {
		return &store.ConstraintError{Reason: "Software links changed. Review the current selections before editing again."}
	}
	var changed []domain.EntityRef
	for ref := range desired {
		if _, exists := current[ref]; !exists {
			changed = append(changed, ref)
		}
	}
	for ref := range current {
		if _, keep := desired[ref]; !keep {
			changed = append(changed, ref)
		}
	}
	if len(changed) == 0 {
		return nil
	}
	slices.SortFunc(changed, func(a, b domain.EntityRef) int {
		if a.Type != b.Type {
			return cmp.Compare(a.Type, b.Type)
		}
		return cmp.Compare(a.ID, b.ID)
	})
	labels, err := d.cat.labelsFor(req.Context(), tx, changed)
	if err != nil {
		return err
	}
	var changes []domain.FieldChange
	for _, ref := range changed {
		if ids, remove := current[ref]; remove {
			for _, id := range ids {
				if err := repo.Delete(id); err != nil {
					return err
				}
			}
			changes = append(changes, domain.FieldChange{Field: softwareLinkField(ref.Type), Old: labelOrFallback(labels, ref.Type, ref.ID)})
			continue
		}
		label, ok := labels[fmt.Sprintf("%s:%d", ref.Type, ref.ID)]
		if !ok {
			return &store.ConstraintError{Reason: "A selected " + ref.Type + " no longer exists. Review the remaining choices."}
		}
		rel := domain.Relationship{FromType: "software", FromID: item.ID, Kind: "runs on", ToType: "host", ToID: ref.ID}
		if ref.Type == "service" {
			rel = domain.Relationship{FromType: "service", FromID: ref.ID, Kind: "depends on", ToType: "software", ToID: item.ID}
		}
		if _, err := repo.Create(rel); err != nil {
			return err
		}
		changes = append(changes, domain.FieldChange{Field: softwareLinkField(ref.Type), New: label})
	}
	return d.changelog.WithTx(tx).Create(store.ChangeEvent{EntityType: "software", EntityID: item.ID, Label: item.Label(), Action: domain.ActionUpdate, Actor: actor(req), Changes: changes, CreatedAt: nowRFC3339()})
}
