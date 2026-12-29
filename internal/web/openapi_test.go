package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/Dealisto/almanaut/internal/domain"
)

// everyEntityBase is the /api base for every catalog entity. If a new entity is
// added, this list (and the catalog) grow together; the coverage test then
// checks the spec includes it — with no per-entity spec code.
var everyEntityBase = []string{
	"/api/hosts", "/api/services", "/api/software", "/api/networks", "/api/domains",
	"/api/certificates", "/api/backups", "/api/automations", "/api/hardware", "/api/subscriptions",
	"/api/accounts", "/api/sites", "/api/locations", "/api/racks",
	"/api/contacts", "/api/vlans", "/api/reservations",
	"/api/nics", "/api/ports", "/api/interfaces", "/api/ip-addresses",
}

func TestOpenAPISpecServed(t *testing.T) {
	h := newTestServer(t)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/openapi.json", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("content-type = %q", ct)
	}
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("unmarshal spec: %v", err)
	}
	if doc["openapi"] != "3.0.3" {
		t.Errorf("openapi = %v, want 3.0.3", doc["openapi"])
	}
	info, _ := doc["info"].(map[string]any)
	if info["title"] != "Almanaut API" {
		t.Errorf("info.title = %v", info["title"])
	}
	if info["version"] == "" || info["version"] == nil {
		t.Errorf("info.version missing")
	}
	// Bearer security scheme present and applied globally.
	comps, _ := doc["components"].(map[string]any)
	schemes, _ := comps["securitySchemes"].(map[string]any)
	if _, ok := schemes["bearerToken"]; !ok {
		t.Errorf("securitySchemes.bearerToken missing")
	}
	if _, ok := doc["security"]; !ok {
		t.Errorf("top-level security missing")
	}
}

func TestOpenAPICoversEveryEntityRoute(t *testing.T) {
	h := newTestServer(t)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/openapi.json", nil))
	var doc struct {
		Paths      map[string]map[string]any `json:"paths"`
		Components struct {
			Schemas map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, base := range everyEntityBase {
		item, ok := doc.Paths[base]
		if !ok {
			t.Errorf("missing collection path %q", base)
			continue
		}
		if _, ok := item["get"]; !ok {
			t.Errorf("%q missing GET", base)
		}
		if _, ok := item["post"]; !ok {
			t.Errorf("%q missing POST", base)
		}
		byID, ok := doc.Paths[base+"/{id}"]
		if !ok {
			t.Errorf("missing item path %q/{id}", base)
			continue
		}
		for _, m := range []string{"get", "put", "delete"} {
			if _, ok := byID[m]; !ok {
				t.Errorf("%q/{id} missing %s", base, m)
			}
		}
	}
	// Cross-entity routes are documented too.
	for _, p := range []string{"/api/search", "/api/relationships", "/metrics"} {
		if _, ok := doc.Paths[p]; !ok {
			t.Errorf("missing path %q", p)
		}
	}
}

// TestOpenAPIRefsResolve guards against dangling $ref targets: every referenced
// component schema must be defined. A broken ref makes the document invalid.
func TestOpenAPIRefsResolve(t *testing.T) {
	h := newTestServer(t)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/openapi.json", nil))
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	comps, _ := doc["components"].(map[string]any)
	schemas, _ := comps["schemas"].(map[string]any)
	for _, ref := range collectRefs(doc) {
		name := strings.TrimPrefix(ref, "#/components/schemas/")
		if _, ok := schemas[name]; !ok {
			t.Errorf("dangling $ref %q (schema not defined)", ref)
		}
	}
	// Sanity: at least one entity schema present with custom_fields.
	host, ok := schemas["Host"].(map[string]any)
	if !ok {
		t.Fatalf("Host schema missing")
	}
	props, _ := host["properties"].(map[string]any)
	if _, ok := props["custom_fields"]; !ok {
		t.Errorf("Host schema missing custom_fields")
	}
	if _, ok := props["name"]; !ok {
		t.Errorf("Host schema missing name")
	}
}

func collectRefs(v any) []string {
	var out []string
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			if k == "$ref" {
				if s, ok := val.(string); ok {
					out = append(out, s)
				}
				continue
			}
			out = append(out, collectRefs(val)...)
		}
	case []any:
		for _, e := range t {
			out = append(out, collectRefs(e)...)
		}
	}
	return out
}

// TestEntitySchemaReflection checks the reflection maps Go kinds the way the
// JSON API actually serializes them.
func TestEntitySchemaReflection(t *testing.T) {
	s := entitySchema(reflect.TypeOf(domain.Host{}))
	if s.Type != "object" {
		t.Fatalf("Host schema type = %q", s.Type)
	}
	get := func(name string) *oaSchema {
		t.Helper()
		v, ok := s.Properties.vals[name]
		if !ok {
			t.Fatalf("property %q missing", name)
		}
		return v
	}
	if get("id").Type != "integer" {
		t.Errorf("id type = %q", get("id").Type)
	}
	if get("name").Type != "string" {
		t.Errorf("name type = %q", get("name").Type)
	}
	ips := get("ips")
	if ips.Type != "array" || ips.Items == nil || ips.Items.Type != "string" {
		t.Errorf("ips schema = %+v", ips)
	}
	live := get("liveness")
	if !live.Nullable || live.Type != "object" {
		t.Errorf("liveness should be nullable object, got %+v", live)
	}
	cf := get("custom_fields")
	if cf.Type != "object" || cf.AdditionalProperties == nil {
		t.Errorf("custom_fields schema = %+v", cf)
	}
}

// The agent endpoint must appear in the generated spec: the document is
// advertised as describing every route.
func TestOpenAPIIncludesAgentReport(t *testing.T) {
	h := newTestServer(t)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/openapi.json", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var doc struct {
		Paths map[string]map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	op, ok := doc.Paths["/api/agent/report"]
	if !ok {
		t.Fatalf("spec paths missing /api/agent/report (have %d paths)", len(doc.Paths))
	}
	if _, ok := op["post"]; !ok {
		t.Fatalf("/api/agent/report has no post operation: %v", op)
	}
}

func TestJSONFieldNameSkipsAndFallsBack(t *testing.T) {
	type sample struct {
		Kept    string `json:"kept"`
		Omitted string `json:"omitted,omitempty"`
		Skipped string `json:"-"`
		NoTag   string
	}
	rt := reflect.TypeOf(sample{})
	cases := map[string]struct {
		want string
		skip bool
	}{
		"Kept":    {"kept", false},
		"Omitted": {"omitted", false},
		"Skipped": {"", true},
		"NoTag":   {"NoTag", false},
	}
	for i := 0; i < rt.NumField(); i++ {
		f := rt.Field(i)
		name, skip := jsonFieldName(f)
		c := cases[f.Name]
		if skip != c.skip || (!skip && name != c.want) {
			t.Errorf("%s: got (%q,%v), want (%q,%v)", f.Name, name, skip, c.want, c.skip)
		}
	}
}

// TestAPIDocsPageIncludesAgentReport guards the human-readable docs page
// against the same omission the generated OpenAPI spec had to be fixed for:
// the agent endpoint is not an entity route, so it needs its own hand-added
// section in buildAPIDocs rather than being picked up by the catalog loop.
func TestAPIDocsPageIncludesAgentReport(t *testing.T) {
	h := newTestServer(t)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/docs", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"/api/agent/report", "AgentReport"} {
		if !strings.Contains(body, want) {
			t.Errorf("docs page missing %q", want)
		}
	}
}

func TestAPIDocsPageRenders(t *testing.T) {
	h := newTestServer(t)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/docs", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("content-type = %q", ct)
	}
	body := rec.Body.String()
	for _, want := range []string{"API docs", "/api/hosts", "custom_fields", "openapi.json", "Host"} {
		if !strings.Contains(body, want) {
			t.Errorf("docs page missing %q", want)
		}
	}
}

func TestOpenAPIExternalBackupReports(t *testing.T) {
	h := newTestServer(t)
	rec := getJSONResp(t, h, "/api/openapi.json")
	var doc struct {
		Paths      map[string]map[string]any `json:"paths"`
		Components struct {
			Schemas map[string]struct {
				Properties map[string]any `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Paths["/api/backups/{id}/runs"]["post"] == nil || doc.Paths["/api/backups/{id}/runs"]["get"] == nil {
		t.Fatal("missing run endpoints")
	}
	p := doc.Components.Schemas["BackupRunReport"].Properties
	if p["run_id"] == nil || p["completed_at"] == nil || p["status"] == nil || p["backup_id"] != nil || p["received_at"] != nil {
		t.Fatalf("incorrect report schema: %+v", p)
	}
	if !strings.Contains(getBody(t, h, "/api/docs"), "/api/backups/{id}/runs") {
		t.Fatal("human reference omits report endpoint")
	}
}

func TestOpenAPIAutomationRuns(t *testing.T) {
	h := newTestServer(t)
	rec := getJSONResp(t, h, "/api/openapi.json")
	var doc struct {
		Paths      map[string]map[string]any
		Components struct {
			Schemas map[string]struct {
				Properties           map[string]any
				AdditionalProperties *bool
			}
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	path := "/api/automations/{id}/runs"
	if doc.Paths[path]["post"] == nil || doc.Paths[path]["get"] == nil || !strings.Contains(getBody(t, h, "/api/docs"), path) {
		t.Fatal("run endpoints missing")
	}
	s := doc.Components.Schemas["AutomationRunReport"]
	if len(s.Properties) != 4 || s.AdditionalProperties == nil || *s.AdditionalProperties {
		t.Fatalf("unexpected report schema %+v", s)
	}
	for _, k := range []string{"run_id", "started_at", "completed_at", "status"} {
		if s.Properties[k] == nil {
			t.Errorf("missing %s", k)
		}
	}
}

func TestSoftwareRecordGuidance(t *testing.T) {
	h := newTestServer(t)
	for path, want := range map[string]string{
		"/software/new":     "New software record",
		"/api/openapi.json": "Create a software record",
		"/api/docs":         "Create a software record",
		"/data":             "Includes software versions and their links.",
	} {
		if !strings.Contains(getBody(t, h, path), want) {
			t.Errorf("%s missing %q", path, want)
		}
	}
}
