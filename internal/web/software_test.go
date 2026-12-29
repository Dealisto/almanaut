package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Dealisto/almanaut/internal/domain"
	"github.com/Dealisto/almanaut/internal/store"
)

func TestSoftwareConnections(t *testing.T) {
	h, _ := newTestServerDB(t)
	create := func(path string, values url.Values) {
		t.Helper()
		if rec := postForm(t, h, path, values); rec.Code != http.StatusSeeOther {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
	}
	for _, name := range []string{"Alpha", "Beta"} {
		create("/hosts", url.Values{"name": {name}, "type": {"vm"}})
	}
	create("/services", url.Values{"name": {"Cluster"}, "kind": {"native"}})
	for _, version := range []string{"18.0", "17.5"} {
		create("/software", url.Values{"name": {"Postgres"}, "version": {version}, "subtype": {"SQL engine"}})
	}
	for _, host := range []string{"host:1", "host:2"} {
		create("/relationships", url.Values{"from": {"software:1"}, "kind": {"runs on"}, "to": {host}})
	}
	create("/relationships", url.Values{"from": {"service:1"}, "kind": {"depends on"}, "to": {"software:1"}})
	detail := getBody(t, h, "/software/1")
	for _, path := range []string{"/hosts/1", "/hosts/2", "/services/1"} {
		if !strings.Contains(detail, `href="`+path+`"`) {
			t.Errorf("missing %s on software", path)
		}
		body := getBody(t, h, path)
		if !strings.Contains(body, `href="/software/1"`) || !strings.Contains(body, "Postgres 18.0") || strings.Contains(body, "Postgres 17.5") {
			t.Errorf("wrong release on %s", path)
		}
	}
	for _, path := range []string{"/search?q=18.0", "/search?q=Postgres+18.0", "/api/search?q=SQL+engine", "/relationships"} {
		if !strings.Contains(getBody(t, h, path), "Postgres 18.0") {
			t.Errorf("missing software label on %s", path)
		}
	}
	create("/software/1/delete", url.Values{})
	if strings.Contains(getBody(t, h, "/api/relationships"), "software") {
		t.Fatal("orphan relationship")
	}
	if !strings.Contains(getBody(t, h, "/software/2"), "Postgres 17.5") {
		t.Fatal("other version missing")
	}
}

func TestSoftwarePermissions(t *testing.T) {
	db := rbacDB(t)
	h := newAuthedTestHandler(t, db)
	editor := seedUserAndLogin(t, h, db, "ed", domain.RoleEditor)
	viewer := seedUserAndLogin(t, h, db, "vic", domain.RoleViewer)
	if _, err := store.NewHostRepo(db).Create(domain.Host{Name: "Alpha", Type: "vm"}); err != nil {
		t.Fatal(err)
	}
	if code := csrfPost(t, h, editor, "/software", "name=Java&version=21&software_links=&host_ids=1"); code != http.StatusSeeOther {
		t.Fatalf("editor create: %d", code)
	}
	for _, path := range []string{"/software", "/software/1"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, withCookie(httptest.NewRequest("GET", path, nil), viewer))
		if rec.Code != 200 || strings.Contains(rec.Body.String(), "/software/new") || strings.Contains(rec.Body.String(), "/software/1/edit") {
			t.Errorf("viewer controls on %s: %d", path, rec.Code)
		}
	}
	for _, path := range []string{"/software", "/software/1", "/software/1/delete"} {
		if code := csrfPost(t, h, viewer, path, "name=changed&software_links=1"); code != http.StatusForbidden {
			t.Errorf("viewer POST %s: %d", path, code)
		}
	}
	if links, err := store.NewRelationshipRepo(db).List(); err != nil || len(links) != 1 || links[0].ToID != 1 {
		t.Fatalf("viewer changed links: %+v %v", links, err)
	}
	rw := mkToken(t, db, "writer", domain.RoleEditor, domain.ScopeReadWrite)
	ro := mkToken(t, db, "reader", domain.RoleEditor, domain.ScopeReadOnly)
	vi := mkToken(t, db, "viewer", domain.RoleViewer, domain.ScopeReadWrite)
	const payload = `{"name":"Python","version":"3.12","subtype":"Runtime"}`
	for _, token := range []string{ro, vi} {
		if code := apiPost(t, h, token, "/api/software", payload); code != http.StatusForbidden {
			t.Errorf("restricted API write: %d", code)
		}
	}
	if code := apiPost(t, h, rw, "/api/software", payload); code != http.StatusCreated {
		t.Fatalf("API create: %d", code)
	}
	if code := apiGet(t, h, ro, "/api/software/2"); code != http.StatusOK {
		t.Errorf("API read: %d", code)
	}
	if code := apiGet(t, h, "", "/api/software"); code != http.StatusUnauthorized {
		t.Errorf("anonymous API read: %d", code)
	}
}

func TestSoftwareCSVPatchKeepsOmittedText(t *testing.T) {
	rs := resource[domain.Software]{sing: "software", parse: parseSoftware}
	old := domain.Software{ID: 1, Name: " Postgres ", Version: " 18.0 ", Subtype: " Database "}
	got, err := rs.csvPreviewItem(csvInputRecord{ID: 1, Fields: map[string]string{"notes": "new"}}, old, csvPatch)
	old.Notes = "new"
	if err != nil || got != old {
		t.Fatalf("notes-only patch = %+v, %v", got, err)
	}
}

func TestSoftwareNameAndVersionFilters(t *testing.T) {
	h, _ := newTestServerDB(t)
	if rec := postForm(t, h, "/software", url.Values{"name": {"Postgres"}, "version": {"18.0"}}); rec.Code != 303 {
		t.Fatal(rec.Code)
	}
	for field, match := range map[string]bool{"Name": false, "Version": true} {
		body := getBody(t, h, "/api/software?field="+field+"&value=18.0")
		if strings.Contains(body, "Postgres") != match {
			t.Errorf("filter %s: %s", field, body)
		}
	}
}
