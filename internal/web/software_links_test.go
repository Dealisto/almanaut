package web

import (
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/Dealisto/almanaut/internal/domain"
	"github.com/Dealisto/almanaut/internal/store"
)

func TestSoftwareFormLinks(t *testing.T) {
	h, db := newTestServerDB(t)
	for _, name := range []string{"Alpha", "Beta"} {
		if _, err := store.NewHostRepo(db).Create(domain.Host{Name: name, Type: "vm"}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.NewServiceRepo(db).Create(domain.Service{Name: name, Kind: "native"}); err != nil {
			t.Fatal(err)
		}
	}
	post := func(path string, f url.Values) {
		t.Helper()
		if rec := postForm(t, h, path, f); rec.Code != 303 {
			t.Fatalf("%s: %d", path, rec.Code)
		}
	}
	rels := store.NewRelationshipRepo(db)
	links := func() []domain.Relationship {
		got, err := rels.List()
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	post("/software", url.Values{"name": {"SQL"}, "software_links": {""}, "host_ids": {"1", "2", "1"}, "service_ids": {"1", "2"}})
	initial := links()
	if len(initial) != 4 || initial[0].ToID != 1 || initial[1].ToID != 2 || initial[2].FromType != "service" || initial[2].FromID != 1 || initial[3].FromID != 2 {
		t.Fatalf("created links: %+v", initial)
	}
	var kept []domain.Relationship
	for _, r := range initial {
		switch {
		case r.FromType == "software" && r.FromID == 1 && r.Kind == "runs on" && r.ToType == "host":
			if r.ToID == 2 {
				kept = append(kept, r)
			}
		case r.ToType == "software" && r.ToID == 1 && r.Kind == "depends on" && r.FromType == "service":
			if r.FromID == 1 {
				kept = append(kept, r)
			}
		default:
			t.Fatalf("wrong direction: %+v", r)
		}
	}
	if len(kept) != 2 {
		t.Fatal(kept)
	}
	// Duplicates can be entered through Relationships. Keep their original IDs.
	for _, r := range []domain.Relationship{
		kept[0],
		{FromType: "software", FromID: 1, Kind: "runs on", ToType: "service", ToID: 2},
		{FromType: "host", FromID: 1, Kind: "runs on", ToType: "software", ToID: 1},
		{FromType: "software", FromID: 1, Kind: "depends on", ToType: "host", ToID: 1},
	} {
		id, err := rels.Create(r)
		if err != nil {
			t.Fatal(err)
		}
		r.ID = id
		kept = append(kept, r)
	}
	if body := getBody(t, h, "/software"); !strings.Contains(body, `href="/software/1#connections">2 hosts, 2 services</a>`) {
		t.Fatal("wrong distinct usage")
	}
	edit := getBody(t, h, "/software/1/edit")
	if strings.Count(edit, " checked") != 4 || !strings.Contains(edit, "Installed on") || !strings.Contains(edit, "Used by") {
		t.Fatal("wrong edit selections")
	}
	f := url.Values{"name": {"SQL"}, "software_links": {"1,2,3,4,5"}, "host_ids": {"2"}, "service_ids": {"1"}}
	post("/software/1", f)
	if got := links(); !reflect.DeepEqual(got, kept) {
		t.Fatalf("partial removal: %+v, want %+v", got, kept)
	}
	if !strings.Contains(getBody(t, h, "/software"), "1 host, 1 service</a>") {
		t.Fatal("wrong usage after removal")
	}
	if !strings.Contains(getBody(t, h, "/software/1"), `href="/services/2"`) {
		t.Fatal("inverted link hidden")
	}
	history, err := store.NewChangelogRepo(db).ListForEntity("software", 1)
	if err != nil || len(history) < 2 || len(history[0].Changes) != 2 || history[0].Changes[0].Old == "" {
		t.Fatalf("history: %+v %v", history, err)
	}
	if rec := postForm(t, h, "/software/1", f); !strings.Contains(rec.Body.String(), "changed") || !strings.Contains(rec.Body.String(), `href="/software/1/edit">Open the current record`) {
		t.Fatal("stale form accepted")
	}
	post("/software/1", url.Values{"name": {"legacy"}})
	if got := links(); !reflect.DeepEqual(got, kept) {
		t.Fatal("legacy form removed links")
	}
	post("/software/1", url.Values{"name": {"legacy"}, "software_links": {fmt.Sprintf("%d,%d,5", kept[0].ID, kept[1].ID)}})
	if got := links(); !reflect.DeepEqual(got, kept[3:]) {
		t.Fatalf("clear all: %+v", got)
	}
	if !strings.Contains(getBody(t, h, "/software"), "0 hosts, 0 services</a>") {
		t.Fatal("inverted links counted")
	}
}

func TestSoftwareFormRollback(t *testing.T) {
	h, db := newTestServerDB(t)
	if _, err := store.NewHostRepo(db).Create(domain.Host{Name: "Alpha", Type: "vm"}); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"host_ids", "service_ids"} {
		resp := postForm(t, h, "/software", url.Values{"name": {"Engine"}, field: {"1"}})
		if resp.Code == 303 || !strings.Contains(resp.Body.String(), "Missing software link state") {
			t.Errorf("accepted %s without link state", field)
		}
	}
	f := url.Values{"name": {"Engine"}, "software_links": {""}, "host_ids": {"1"}, "service_ids": {"99"}}
	rec := postForm(t, h, "/software", f)
	if rec.Code == 303 || !strings.Contains(rec.Body.String(), `name="host_ids" value="1" checked`) {
		t.Error("missing service should reject save and retain host draft")
	}
	f.Del("service_ids")
	if _, err := db.Exec(`CREATE TRIGGER fail_link BEFORE INSERT ON relationships BEGIN SELECT RAISE(ABORT,'link failure'); END`); err != nil {
		t.Fatal(err)
	}
	if rec := postForm(t, h, "/software", f); rec.Code != 500 {
		t.Errorf("link error: %d", rec.Code)
	}
	for _, table := range []string{"software", "relationships", "changelog"} {
		var n int
		if err := db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s: %d rows, %v", table, n, err)
		}
	}
}

func TestSoftwareFormLargeList(t *testing.T) {
	h, db := newTestServerDB(t)
	if _, err := db.Exec(`WITH RECURSIVE nums(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM nums WHERE n<1200)
 INSERT INTO hosts(name,type) SELECT printf('Node-%04d',n),'vm' FROM nums`); err != nil {
		t.Fatal(err)
	}
	f := url.Values{"name": {"Engine"}, "software_links": {""}, "host_ids": {"1"}, "link_search": {"NODE-1200"}, "filter_links": {"1"}}
	rec := postForm(t, h, "/software", f)
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, "Node-1200") || strings.Contains(body, "Node-0020") || !strings.Contains(body, `name="host_ids" value="1" checked`) {
		t.Fatalf("search lost selection or returned wrong results: %d", rec.Code)
	}
	if n, err := store.NewSoftwareRepo(db).Count(); err != nil || n != 0 {
		t.Fatal("search saved the form")
	}
	f.Del("filter_links")
	f.Add("host_ids", "1200")
	if rec := postForm(t, h, "/software", f); rec.Code != 303 {
		t.Fatal(rec.Code)
	}
	if !strings.Contains(getBody(t, h, "/software"), "2 hosts, 0 services</a>") {
		t.Fatal("selection lost across search")
	}
}

func TestSoftwareEditLinkHistoryFailureRollsBack(t *testing.T) {
	h, db := newTestServerDB(t)
	for _, name := range []string{"Alpha", "Beta"} {
		if _, err := store.NewHostRepo(db).Create(domain.Host{Name: name, Type: "vm"}); err != nil {
			t.Fatal(err)
		}
	}
	if rec := postForm(t, h, "/software", url.Values{"name": {"Original"}, "software_links": {""}, "host_ids": {"1"}}); rec.Code != 303 {
		t.Fatal(rec.Code)
	}
	if _, err := db.Exec(`CREATE TRIGGER fail_history BEFORE INSERT ON changelog
   WHEN NEW.changes LIKE '%Installed on%' BEGIN SELECT RAISE(ABORT,'history failure'); END`); err != nil {
		t.Fatal(err)
	}
	if rec := postForm(t, h, "/software/1", url.Values{"name": {"Updated"}, "software_links": {"1"}, "host_ids": {"2"}}); rec.Code != 500 {
		t.Fatal(rec.Code)
	}
	item, err := store.NewSoftwareRepo(db).Get(1)
	if err != nil || item.Name != "Original" {
		t.Fatalf("record changed: %+v %v", item, err)
	}
	links, err := store.NewRelationshipRepo(db).List()
	if err != nil || len(links) != 1 || links[0].ToID != 1 || links[0].ID != 1 {
		t.Fatalf("links changed: %+v %v", links, err)
	}
	events, err := store.NewChangelogRepo(db).ListForEntity("software", 1)
	if err != nil || len(events) != 2 {
		t.Fatalf("history changed: %+v %v", events, err)
	}
}
