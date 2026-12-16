package web

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/Dealisto/almanaut/internal/agentapi"
	"github.com/Dealisto/almanaut/internal/automationcontrol"
	"github.com/Dealisto/almanaut/internal/domain"
)

// This file generates an OpenAPI 3 document and a human-readable docs page
// directly from the entity catalog. The whole point is that adding a catalog
// entity requires no manual spec edits: every schema is reflected from the
// entity's Go struct (its json tags), and every path is derived from the
// resource's route base — exactly like the CRUD handlers and global search.

// oaSchema is a minimal OpenAPI/JSON-Schema node. When Ref is set the node
// marshals as a bare {"$ref": …} and all other fields are ignored, matching the
// JSON-Schema reference rule.
type oaSchema struct {
	Ref                       string
	Type                      string
	Format                    string
	Nullable                  bool
	Items                     *oaSchema
	Properties                *oaProps
	AdditionalProperties      *oaSchema // non-nil marks a free-form/typed object map; empty node → `true`
	Description               string
	Required                  []string
	Enum                      []string
	OneOf                     []*oaSchema
	Closed                    bool
	Minimum, Maximum, Default *int
}

func (s *oaSchema) isEmpty() bool {
	return s.Ref == "" && s.Type == "" && s.Format == "" && !s.Nullable &&
		s.Items == nil && s.Properties == nil && s.AdditionalProperties == nil && s.Description == "" && len(s.Required) == 0 && len(s.Enum) == 0 && len(s.OneOf) == 0 && !s.Closed && s.Minimum == nil && s.Maximum == nil && s.Default == nil
}

func (s *oaSchema) MarshalJSON() ([]byte, error) {
	if s.Ref != "" {
		return json.Marshal(map[string]string{"$ref": s.Ref})
	}
	m := map[string]any{}
	if s.Type != "" {
		m["type"] = s.Type
	}
	if s.Format != "" {
		m["format"] = s.Format
	}
	if s.Nullable {
		m["nullable"] = true
	}
	if s.Items != nil {
		m["items"] = s.Items
	}
	if s.Properties != nil && len(s.Properties.keys) > 0 {
		m["properties"] = s.Properties
	}
	if len(s.Required) > 0 {
		m["required"] = s.Required
	}
	if len(s.Enum) > 0 {
		m["enum"] = s.Enum
	}
	if len(s.OneOf) != 0 {
		m["oneOf"] = s.OneOf
	}
	if s.Closed {
		m["additionalProperties"] = false
	} else if s.AdditionalProperties != nil {
		if s.AdditionalProperties.isEmpty() {
			m["additionalProperties"] = true // free-form object
		} else {
			m["additionalProperties"] = s.AdditionalProperties
		}
	}
	if s.Description != "" {
		m["description"] = s.Description
	}
	if s.Minimum != nil {
		m["minimum"] = *s.Minimum
	}
	if s.Maximum != nil {
		m["maximum"] = *s.Maximum
	}
	if s.Default != nil {
		m["default"] = *s.Default
	}
	return json.Marshal(m)
}

// oaProps is an insertion-ordered property set. JSON objects are unordered, but
// preserving struct field order keeps the generated spec (and docs page) stable
// and readable rather than alphabetized.
type oaProps struct {
	keys []string
	vals map[string]*oaSchema
}

func newProps() *oaProps { return &oaProps{vals: map[string]*oaSchema{}} }

func (p *oaProps) set(k string, v *oaSchema) {
	if _, ok := p.vals[k]; !ok {
		p.keys = append(p.keys, k)
	}
	p.vals[k] = v
}

func (p *oaProps) MarshalJSON() ([]byte, error) {
	var b strings.Builder
	b.WriteByte('{')
	for i, k := range p.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		kb, err := json.Marshal(k)
		if err != nil {
			return nil, err
		}
		b.Write(kb)
		b.WriteByte(':')
		vb, err := json.Marshal(p.vals[k])
		if err != nil {
			return nil, err
		}
		b.Write(vb)
	}
	b.WriteByte('}')
	return []byte(b.String()), nil
}

var timeType = reflect.TypeOf(time.Time{})

// schemaForType reflects a Go type into a JSON-Schema node, mapping kinds the
// way encoding/json serializes them. Pointers become nullable; time.Time is a
// date-time string; structs recurse into ordered object properties using their
// json tags (matching the actual API output).
func schemaForType(t reflect.Type) *oaSchema {
	switch t.Kind() {
	case reflect.Pointer:
		s := schemaForType(t.Elem())
		s.Nullable = true
		return s
	case reflect.String:
		return &oaSchema{Type: "string"}
	case reflect.Bool:
		return &oaSchema{Type: "boolean"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return &oaSchema{Type: "integer"}
	case reflect.Float32, reflect.Float64:
		return &oaSchema{Type: "number"}
	case reflect.Slice, reflect.Array:
		return &oaSchema{Type: "array", Items: schemaForType(t.Elem())}
	case reflect.Map:
		return &oaSchema{Type: "object", AdditionalProperties: schemaForType(t.Elem())}
	case reflect.Struct:
		if t == timeType {
			return &oaSchema{Type: "string", Format: "date-time"}
		}
		props := newProps()
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			name, skip := jsonFieldName(f)
			if skip {
				continue
			}
			props.set(name, schemaForType(f.Type))
		}
		return &oaSchema{Type: "object", Properties: props}
	default:
		return &oaSchema{}
	}
}

// jsonFieldName resolves a struct field's serialized name from its json tag,
// mirroring encoding/json: `json:"-"` is skipped, an empty/absent name falls
// back to the Go field name, and tag options after the first comma are ignored.
func jsonFieldName(f reflect.StructField) (name string, skip bool) {
	tag := f.Tag.Get("json")
	if tag == "-" {
		return "", true
	}
	first, _, _ := strings.Cut(tag, ",")
	if first == "" {
		return f.Name, false
	}
	return first, false
}

// entitySchema is a resource's reflected object schema with the API's synthetic
// custom_fields object folded in, so the spec matches what the JSON handlers
// actually emit (see mergeCustomFields).
func entitySchema(t reflect.Type) *oaSchema {
	s := schemaForType(t)
	if s.Properties == nil {
		s.Properties = newProps()
	}
	if t == reflect.TypeOf(domain.Host{}) {
		if protection := s.Properties.vals["agent_protected_fields"]; protection != nil {
			protection.Nullable = true
			protection.Description = "Fields the inventory agent must preserve: ips, os, cpu, ram, disk. Names must be unique. Omitted or null preserves the policy on update; an explicit empty array clears it. Raw observations remain available."
		}
	}
	if t == reflect.TypeOf(domain.Backup{}) {
		if interval := s.Properties.vals["expected_interval_hours"]; interval != nil {
			interval.Description = "Expected successful external backup interval in hours (0 disables, maximum 87600). Omitted or null preserves the policy on updates."
		}
	}
	if t == reflect.TypeOf(domain.Automation{}) {
		s.Properties.vals["scheduler_kind"].Description = "Scheduler kind: " + strings.Join(domain.SchedulerKinds, ", ") + "."
		s.Properties.vals["script_path"].Description = "Documented path on the host."
		s.Properties.vals["schedule"].Description = "Literal schedule as configured on the host."
		interval := s.Properties.vals["expected_interval_minutes"]
		zero, limit := 0, domain.MaxAutomationIntervalMinutes
		interval.Minimum, interval.Maximum = &zero, &limit
		interval.Description = "Expected reporting interval in minutes. Zero disables late-report checks."
	}
	s.Properties.set("custom_fields", &oaSchema{
		Type:                 "object",
		AdditionalProperties: &oaSchema{},
		Description:          "User-defined custom field values keyed by field name.",
	})
	return s
}

func schemaRef(name string) *oaSchema { return &oaSchema{Ref: "#/components/schemas/" + name} }

// apiResourceInfo is one entity's contribution to the OpenAPI document: its
// route base, the component-schema name, and the reflected schema itself.
type apiResourceInfo struct {
	Title      string // list title, used as the OpenAPI tag ("Hosts")
	Singular   string // "host"
	Base       string // "/api/hosts"
	SchemaName string // "Host"
	Schema     *oaSchema
}

// apiResource describes this resource for the OpenAPI document. The type
// parameter T is the entity struct, reflected for its schema — this is what
// makes the spec catalog-driven (no per-entity spec code).
func (rs resource[T]) apiResource() apiResourceInfo {
	var zero T
	t := reflect.TypeOf(zero)
	return apiResourceInfo{
		Title:      rs.title,
		Singular:   rs.sing,
		Base:       "/api" + rs.basePath(),
		SchemaName: t.Name(),
		Schema:     entitySchema(t),
	}
}

// --- OpenAPI document structure (top-level ordering fixed by struct fields;
// maps like paths/schemas are unordered in JSON, which is fine — only property
// order within a schema matters for readability, and oaProps preserves that). ---

type openAPIDoc struct {
	OpenAPI    string                 `json:"openapi"`
	Info       oaInfo                 `json:"info"`
	Servers    []oaServer             `json:"servers"`
	Security   []map[string][]string  `json:"security"`
	Paths      map[string]*oaPathItem `json:"paths"`
	Components oaComponents           `json:"components"`
}

type oaInfo struct {
	Title       string `json:"title"`
	Version     string `json:"version"`
	Description string `json:"description,omitempty"`
}

type oaServer struct {
	URL string `json:"url"`
}

type oaComponents struct {
	Schemas         map[string]*oaSchema        `json:"schemas"`
	SecuritySchemes map[string]oaSecurityScheme `json:"securitySchemes"`
}

type oaSecurityScheme struct {
	Type        string `json:"type"`
	Scheme      string `json:"scheme,omitempty"`
	Description string `json:"description,omitempty"`
}

type oaPathItem struct {
	Get    *oaOperation `json:"get,omitempty"`
	Post   *oaOperation `json:"post,omitempty"`
	Put    *oaOperation `json:"put,omitempty"`
	Delete *oaOperation `json:"delete,omitempty"`
}

type oaOperation struct {
	Security    []map[string][]string `json:"security,omitempty"`
	Tags        []string              `json:"tags,omitempty"`
	Summary     string                `json:"summary"`
	Parameters  []oaParameter         `json:"parameters,omitempty"`
	RequestBody *oaRequestBody        `json:"requestBody,omitempty"`
	Responses   map[string]oaResponse `json:"responses"`
}

type oaParameter struct {
	Name        string    `json:"name"`
	In          string    `json:"in"`
	Required    bool      `json:"required"`
	Schema      *oaSchema `json:"schema"`
	Description string    `json:"description,omitempty"`
}

type oaRequestBody struct {
	Required bool                   `json:"required"`
	Content  map[string]oaMediaType `json:"content"`
}

type oaMediaType struct {
	Schema *oaSchema `json:"schema"`
}

type oaResponse struct {
	Description string                 `json:"description"`
	Content     map[string]oaMediaType `json:"content,omitempty"`
	Headers     map[string]oaHeader    `json:"headers,omitempty"`
}

type oaHeader struct {
	Description string    `json:"description"`
	Schema      *oaSchema `json:"schema"`
}

func jsonBody(ref string) *oaRequestBody {
	return &oaRequestBody{Required: true, Content: map[string]oaMediaType{
		"application/json": {Schema: schemaRef(ref)},
	}}
}

func jsonResp(desc, ref string) oaResponse {
	return oaResponse{Description: desc, Content: map[string]oaMediaType{
		"application/json": {Schema: schemaRef(ref)},
	}}
}

func jsonArrayResp(desc, ref string) oaResponse {
	return oaResponse{Description: desc, Content: map[string]oaMediaType{
		"application/json": {Schema: &oaSchema{Type: "array", Items: schemaRef(ref)}},
	}}
}

func errorResp(desc string) oaResponse { return jsonResp(desc, "Error") }

var idParam = oaParameter{Name: "id", In: "path", Required: true, Schema: &oaSchema{Type: "integer", Format: "int64"}}

// buildOpenAPIDoc assembles the whole document from the catalog resources.
func buildOpenAPIDoc(resources []mountable, version string) *openAPIDoc {
	if version == "" {
		version = "dev"
	}
	doc := &openAPIDoc{
		OpenAPI: "3.0.3",
		Info: oaInfo{
			Title:   "Almanaut API",
			Version: version,
			Description: "Read-write JSON API for the almanaut homelab CMDB. Reads accept a " +
				"session cookie or a bearer API token; writes require a bearer token.",
		},
		Servers:  []oaServer{{URL: "/"}},
		Security: []map[string][]string{{"bearerToken": {}}},
		Paths:    map[string]*oaPathItem{},
		Components: oaComponents{
			Schemas: map[string]*oaSchema{
				"Error": {Type: "object", Properties: func() *oaProps {
					p := newProps()
					p.set("error", &oaSchema{Type: "string"})
					return p
				}()},
				"HostType":     schemaForType(reflect.TypeOf(domain.HostType{})),
				"Relationship": schemaForType(reflect.TypeOf(domain.Relationship{})),
				"SearchResult": schemaForType(reflect.TypeOf(searchEntry{})),
			},
			SecuritySchemes: map[string]oaSecurityScheme{
				"bearerToken": {
					Type:        "http",
					Scheme:      "bearer",
					Description: "Personal API token (alm_…) created at /account/tokens.",
				},
			},
		},
	}

	for _, rs := range resources {
		info := rs.apiResource()
		doc.Components.Schemas[info.SchemaName] = info.Schema
		tag := info.Title

		doc.Paths[info.Base] = &oaPathItem{
			Get: &oaOperation{
				Tags: []string{tag}, Summary: "List a page of " + info.Title,
				Parameters: inventoryParameters(),
				Responses:  map[string]oaResponse{"200": paginatedArrayResp("A page of "+info.Singular+" objects", info.SchemaName), "400": errorResp("Invalid pagination parameters")},
			},
			Post: &oaOperation{
				Tags: []string{tag}, Summary: "Create a " + info.Singular,
				RequestBody: jsonBody(info.SchemaName),
				Responses: map[string]oaResponse{
					"201": jsonResp("The created "+info.Singular, info.SchemaName),
					"400": errorResp("Validation or malformed-JSON error"),
					"413": errorResp("Request body exceeds 32 MiB"),
				},
			},
		}
		doc.Paths[info.Base+"/{id}"] = &oaPathItem{
			Get: &oaOperation{
				Tags: []string{tag}, Summary: "Get one " + info.Singular, Parameters: []oaParameter{idParam},
				Responses: map[string]oaResponse{
					"200": jsonResp("The requested "+info.Singular, info.SchemaName),
					"404": errorResp(info.Singular + " not found"),
				},
			},
			Put: &oaOperation{
				Tags: []string{tag}, Summary: "Replace a " + info.Singular + " (full update, not a partial patch)",
				Parameters: []oaParameter{idParam}, RequestBody: jsonBody(info.SchemaName),
				Responses: map[string]oaResponse{
					"200": jsonResp("The updated "+info.Singular, info.SchemaName),
					"400": errorResp("Validation or malformed-JSON error"),
					"404": errorResp(info.Singular + " not found"),
					"413": errorResp("Request body exceeds 32 MiB"),
				},
			},
			Delete: &oaOperation{
				Tags: []string{tag}, Summary: "Delete a " + info.Singular, Parameters: []oaParameter{idParam},
				Responses: map[string]oaResponse{
					"204": {Description: "Deleted"},
					"409": errorResp("Referenced inventory must be unassigned before deletion"),
					"404": errorResp(info.Singular + " not found"),
				},
			},
		}
	}

	doc.Components.Schemas["BackupRun"] = schemaForType(reflect.TypeOf(domain.BackupRun{}))
	doc.Components.Schemas["BackupRunReport"] = backupRunReportSchema()
	doc.Paths["/api/backups/{id}/runs"] = &oaPathItem{
		Get: &oaOperation{Tags: []string{"Backup jobs"}, Summary: "List the latest 200 reported runs, newest completion first", Parameters: []oaParameter{idParam}, Responses: map[string]oaResponse{"200": jsonArrayResp("Retained external job outcomes", "BackupRun"), "404": errorResp("Backup not found")}},
		Post: &oaOperation{Tags: []string{"Backup jobs"}, Summary: "Report a completed external backup run; requires a read-write bearer token", Parameters: []oaParameter{idParam}, RequestBody: jsonBody("BackupRunReport"), Responses: map[string]oaResponse{
			"201": jsonResp("New run recorded atomically with history and webhook delivery", "BackupRun"),
			"200": jsonResp("Identical retained run already recorded; no duplicate events", "BackupRun"),
			"400": errorResp("Invalid run report"), "401": errorResp("Bearer token required"), "403": errorResp("Read-write token and editor or admin role required"), "404": errorResp("Backup not found"), "409": errorResp("Conflicting run_id or report outside retained history"), "413": errorResp("Report exceeds 16 KiB"),
		}},
	}

	doc.Components.Schemas["ControlPoll"] = controlSchema(reflect.TypeOf(automationcontrol.Poll{}))
	doc.Components.Schemas["ControlReply"] = controlSchema(reflect.TypeOf(automationcontrol.Reply{}))
	doc.Components.SecuritySchemes["controlGrant"] = oaSecurityScheme{Type: "http", Scheme: "bearer", Description: "Dedicated polling credential issued to one systemd automation"}
	doc.Paths["/api/automation-control/poll"] = &oaPathItem{Post: &oaOperation{
		Tags: []string{"Automations"}, Summary: "Report observed timer state and acknowledge an action; receive at most one pending request",
		Security: []map[string][]string{{"controlGrant": {}}}, RequestBody: jsonBody("ControlPoll"),
		Responses: map[string]oaResponse{"200": jsonResp("Empty object when idle, otherwise one bounded typed action", "ControlReply"),
			"400": errorResp("Invalid control message"), "401": errorResp("Invalid or revoked control credential"), "404": errorResp("Host control is disabled"), "409": errorResp("Unrecognized or conflicting receipt"), "413": errorResp("Control message exceeds 16 KiB"), "415": errorResp("Expected application/json")},
	}}
	doc.Components.SecuritySchemes["scriptUpload"] = oaSecurityScheme{Type: "http", Scheme: "bearer", Description: "Write-only credential issued for one automation"}
	doc.Paths["/api/automations/{id}/script"] = &oaPathItem{Put: &oaOperation{
		Tags: []string{"Automations"}, Summary: "Replace the private script copy",
		Security:    []map[string][]string{{"scriptUpload": {}}},
		Parameters:  []oaParameter{idParam, {Name: "X-Captured-At", In: "header", Required: true, Schema: &oaSchema{Type: "string", Format: "date-time"}}},
		RequestBody: &oaRequestBody{Required: true, Content: map[string]oaMediaType{"text/plain": {Schema: &oaSchema{Type: "string", Description: "UTF-8 script copy, up to 65536 bytes"}}}},
		Responses: map[string]oaResponse{"204": {Description: "Copy accepted"}, "400": errorResp("Invalid timestamp or text"),
			"401": errorResp("Invalid upload credential"), "409": errorResp("Older or conflicting capture"), "413": errorResp("Script exceeds 64 KiB"), "415": errorResp("Expected text/plain")},
	}}
	doc.Components.Schemas["AutomationRunReport"] = automationRunReportSchema()
	doc.Paths["/api/automations/{id}/runs"] = &oaPathItem{
		Get: &oaOperation{Tags: []string{"Automations"}, Summary: "List up to 200 runs, newest event first", Parameters: []oaParameter{idParam}, Responses: map[string]oaResponse{
			"200": jsonArrayResp("Retained run reports", "AutomationRunReport"), "401": errorResp("Authentication required"), "403": errorResp("Inventory read access required"), "404": errorResp("Automation not found"),
		}},
		Post: &oaOperation{Tags: []string{"Automations"}, Summary: "Report a start or completion with an automation-report or read-write bearer token", Parameters: []oaParameter{idParam}, RequestBody: jsonBody("AutomationRunReport"), Responses: map[string]oaResponse{
			"201": jsonResp("New run", "AutomationRunReport"), "200": jsonResp("Existing run completed or retry acknowledged", "AutomationRunReport"),
			"400": errorResp("Invalid report"), "401": errorResp("Bearer token required"), "403": errorResp("Reporting scope and editor or administrator role required"), "404": errorResp("Automation not found"),
			"409": errorResp("Conflicting run evidence or report outside retained history"), "413": errorResp("Report exceeds 16 KiB"),
		}},
	}

	// Catalog settings are not entities with relationships or custom fields.
	doc.Paths["/api/host-types"] = &oaPathItem{Get: &oaOperation{
		Tags: []string{"General"}, Summary: "List available host type names and labels",
		Responses: map[string]oaResponse{"200": jsonArrayResp("Host type catalog", "HostType")},
	}}
	// Cross-entity endpoints, tagged "General".
	doc.Paths["/api/search"] = &oaPathItem{Get: &oaOperation{
		Tags: []string{"General"}, Summary: "Search entities by free-text query",
		Parameters: append(pagingParameters(), oaParameter{Name: "q", In: "query", Required: true, Schema: &oaSchema{Type: "string"}, Description: "Unicode case-insensitive search across entity fields, custom values and tags"}),
		Responses:  map[string]oaResponse{"200": paginatedArrayResp("A page of matching entities", "SearchResult"), "400": errorResp("Invalid pagination parameters")},
	}}
	doc.Paths["/api/relationships"] = &oaPathItem{Get: &oaOperation{
		Tags: []string{"General"}, Summary: "List a page of relationships ordered by ID",
		Parameters: pagingParameters(),
		Responses:  map[string]oaResponse{"200": paginatedArrayResp("A page of relationships", "Relationship"), "400": errorResp("Invalid pagination parameters")},
	}}
	doc.Paths["/metrics"] = &oaPathItem{Get: &oaOperation{
		Tags: []string{"General"}, Summary: "Prometheus metrics (text exposition format)",
		Responses: map[string]oaResponse{"200": {Description: "Prometheus metrics", Content: map[string]oaMediaType{
			"text/plain": {Schema: &oaSchema{Type: "string"}},
		}}},
	}}

	// The on-host agent's check-in endpoint. Not an entity route — it does not
	// follow the list/create/get/replace/delete shape the catalog loop above
	// builds, so it is added by hand here, tagged "Agent" rather than folded
	// into "General" or swept into the entity coverage test's expectations.
	doc.Components.Schemas["AgentReport"] = schemaForType(reflect.TypeOf(agentapi.Report{}))
	doc.Components.Schemas["AgentReportResult"] = &oaSchema{
		Type: "object",
		Properties: func() *oaProps {
			p := newProps()
			p.set("host_id", &oaSchema{Type: "integer", Format: "int64"})
			p.set("changed", &oaSchema{Type: "array", Items: &oaSchema{Type: "string"}})
			return p
		}(),
	}
	doc.Paths["/api/agent/report"] = &oaPathItem{
		Post: &oaOperation{
			Tags:        []string{"Agent"},
			Summary:     "Ingest one host-fact report from almanaut-agent",
			RequestBody: jsonBody("AgentReport"),
			Responses: map[string]oaResponse{
				"200": jsonResp("Report accepted; the affected host id and which fields it changed", "AgentReportResult"),
				"400": errorResp("Malformed JSON, failed Report.Validate, or an unsupported schema_version"),
				"401": errorResp("Missing or invalid bearer token"),
				"403": errorResp("Token scope is not agent"),
				"409": errorResp("agent_id is already bound to a different machine"),
				"413": errorResp("Request body exceeds 32 MiB"),
				"422": errorResp("multiple unbound hosts match the reported hostname or IP addresses; resolve inventory ambiguity before retrying"),
			},
		},
	}
	return doc
}

// openAPISpec serves the generated OpenAPI 3 document. The document is built and
// marshaled once at construction (it is a pure function of the fixed catalog and
// version) and the same bytes are served on every request.
func openAPISpec(resources []mountable, version string) http.HandlerFunc {
	body, err := json.MarshalIndent(buildOpenAPIDoc(resources, version), "", "  ")
	return func(w http.ResponseWriter, r *http.Request) {
		if err != nil {
			apiServerError(w, r, err)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write(body)
	}
}

// --- Human-readable docs page ---

type apiDocsData struct {
	Title    string
	Version  string
	SpecURL  string
	Sections []apiDocSection
	Schemas  []apiDocSchema
}

type apiDocSection struct {
	Name      string
	Endpoints []apiDocEndpoint
}

type apiDocEndpoint struct {
	Method  string
	Path    string
	Summary string
}

type apiDocSchema struct {
	Name   string
	Fields []apiDocField
}

type apiDocField struct {
	Name string
	Type string
}

// typeLabel renders a schema node as a short human type for the docs table,
// e.g. "string", "integer", "array<string>", "object", or a schema name for a
// $ref.
func typeLabel(s *oaSchema) string {
	switch {
	case s.Ref != "":
		return strings.TrimPrefix(s.Ref, "#/components/schemas/")
	case s.Type == "array":
		if s.Items != nil {
			return "array<" + typeLabel(s.Items) + ">"
		}
		return "array"
	case s.Format != "":
		return s.Type + " (" + s.Format + ")"
	default:
		return s.Type
	}
}

// buildAPIDocs projects the OpenAPI document into the view model the docs
// template renders: one endpoint section per entity (plus a General section)
// and a field table per component schema.
func buildAPIDocs(resources []mountable, version string) apiDocsData {
	if version == "" {
		version = "dev"
	}
	data := apiDocsData{Title: "API docs", Version: version, SpecURL: "/api/openapi.json"}

	for _, rs := range resources {
		info := rs.apiResource()
		data.Sections = append(data.Sections, apiDocSection{
			Name: info.Title,
			Endpoints: []apiDocEndpoint{
				{"GET", info.Base, "List a page of " + info.Title},
				{"POST", info.Base, "Create a " + info.Singular},
				{"GET", info.Base + "/{id}", "Get one " + info.Singular},
				{"PUT", info.Base + "/{id}", "Replace a " + info.Singular},
				{"DELETE", info.Base + "/{id}", "Delete a " + info.Singular},
			},
		})
		data.Schemas = append(data.Schemas, apiDocSchema{Name: info.SchemaName, Fields: schemaFields(info.Schema)})
	}
	data.Sections = append(data.Sections, apiDocSection{
		Name: "General",
		Endpoints: []apiDocEndpoint{
			{"GET", "/api/search?q=", "Search entities by free-text query"},
			{"GET", "/api/relationships", "List a page of relationships (page, per_page)"},
			{"GET", "/api/host-types", "List available host type names and labels"},
			{"GET", "/metrics", "Prometheus metrics"},
			{"POST", "/api/automation-control/poll", "Poll with a dedicated per-automation host control credential"},
			{"PUT", "/api/automations/{id}/script", "Upload a bounded private copy with its write-only credential"},
			{"GET", "/api/openapi.json", "This API's OpenAPI 3 document"},
		},
	})
	// The on-host agent's check-in endpoint, same reasoning as its hand-added
	// entry in buildOpenAPIDoc: it is not an entity route, so it gets its own
	// section rather than being forced into the catalog loop above.
	data.Sections = append(data.Sections, apiDocSection{
		Name: "Agent",
		Endpoints: []apiDocEndpoint{
			{"POST", "/api/agent/report", "Ingest one report from almanaut-agent"},
		},
	})
	data.Schemas = append(data.Schemas, apiDocSchema{
		Name:   "AgentReport",
		Fields: schemaFields(schemaForType(reflect.TypeOf(agentapi.Report{}))),
	})
	data.Sections = append(data.Sections, apiDocSection{Name: "Backup jobs", Endpoints: []apiDocEndpoint{
		{"GET", "/api/backups/{id}/runs", "List the latest 200 reported outcomes"},
		{"POST", "/api/backups/{id}/runs", "Report an external run with a read-write bearer token; run_id is idempotent within retained history"},
	}})
	data.Schemas = append(data.Schemas, apiDocSchema{Name: "BackupRunReport", Fields: schemaFields(backupRunReportSchema())}, apiDocSchema{Name: "BackupRun", Fields: schemaFields(schemaForType(reflect.TypeOf(domain.BackupRun{})))})
	data.Sections = append(data.Sections, apiDocSection{Name: "Automation runs", Endpoints: []apiDocEndpoint{
		{"GET", "/api/automations/{id}/runs", "List the most recent 200 starts and completions"},
		{"POST", "/api/automations/{id}/runs", "Submit a run report with an automation-report or read-write bearer token"},
	}})
	data.Schemas = append(data.Schemas, apiDocSchema{Name: "AutomationRunReport", Fields: schemaFields(automationRunReportSchema())})

	return data
}

// Control messages distinguish an omitted field from null and reject extra fields.
func controlSchema(t reflect.Type) *oaSchema {
	if t.Kind() == reflect.Pointer {
		return controlSchema(t.Elem())
	}
	if t == reflect.TypeOf(automationcontrol.Schedule{}) {
		return controlScheduleSchema()
	}
	if t.Kind() != reflect.Struct {
		return schemaForType(t)
	}
	s := &oaSchema{Type: "object", Closed: true, Properties: newProps()}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		name, _ := jsonFieldName(f)
		s.Properties.set(name, controlSchema(f.Type))
		if !strings.Contains(f.Tag.Get("json"), ",omitempty") {
			s.Required = append(s.Required, name)
		}
	}
	switch t {
	case reflect.TypeOf(automationcontrol.Poll{}):
		s.Properties.vals["epoch"].Description = "Optional 32-digit lowercase hexadecimal epoch established by local offline clock recovery."
	case reflect.TypeOf(automationcontrol.Request{}):
		s.Properties.vals["id"].Description = "Opaque request ID, optionally prefixed by the recovery epoch and a dot."
		s.Properties.vals["action"].Enum = []string{"pause", "resume", "run_now", "reschedule"}
		s.Properties.vals["schedule"].Description = "Required for reschedule. Omit for other actions."
	case reflect.TypeOf(automationcontrol.Receipt{}):
		s.Properties.vals["code"].Enum = []string{"applied", "denied", "busy", "expired", "uncertain", "failed", automationcontrol.ScheduleTooSoon}
	}
	return s
}

func controlScheduleSchema() *oaSchema {
	bounded := func(lo, hi int) *oaSchema { return &oaSchema{Type: "integer", Minimum: &lo, Maximum: &hi} }
	s := &oaSchema{}
	for _, kind := range []string{"interval", "daily", "weekly"} {
		props := newProps()
		props.set("kind", &oaSchema{Type: "string", Enum: []string{kind}})
		if kind == "interval" {
			props.set("minutes", bounded(1, 10080))
		} else {
			props.set("hour", bounded(0, 23))
			props.set("minute", bounded(0, 59))
			if kind == "weekly" {
				props.set("weekdays", &oaSchema{Type: "array", Items: bounded(1, 7), Description: "One to seven distinct ISO weekdays, Monday = 1."})
			}
		}
		s.OneOf = append(s.OneOf, &oaSchema{Type: "object", Closed: true, Properties: props, Required: props.keys})
	}
	return s
}

func automationRunReportSchema() *oaSchema {
	s := schemaForType(reflect.TypeOf(automationRunReport{}))
	s.Closed = true
	s.Required = []string{"run_id", "status"}
	s.Properties.vals["run_id"].Description = "External identifier (1–200 bytes), reused across a run's start, completion and retries."
	s.Properties.vals["status"].Enum = []string{"running", "success", "failed"}
	s.Properties.vals["started_at"].Format = "date-time"
	s.Properties.vals["started_at"].Description = "Required for running. Optional for a terminal report. Must agree with an existing start."
	s.Properties.vals["completed_at"].Format = "date-time"
	s.Properties.vals["completed_at"].Description = "Required for success or failed. Omit for running. Timestamps allow up to five minutes of clock skew."
	return s
}

func backupRunReportSchema() *oaSchema {
	all := schemaForType(reflect.TypeOf(domain.BackupRun{}))
	props := newProps()
	for _, name := range []string{"run_id", "status", "started_at", "completed_at", "duration_seconds", "size_bytes", "message"} {
		props.set(name, all.Properties.vals[name])
	}
	props.vals["status"].Description = "Required: success or failed."
	props.vals["run_id"].Description = "Required stable external run identifier; identical retries are idempotent within the retained 200-run history."
	props.vals["completed_at"].Description = "Required RFC3339 completion timestamp; at most five minutes in the future."
	return &oaSchema{Type: "object", Properties: props}
}

// schemaFields flattens an object schema's top-level properties (in order) into
// name/type rows for the docs table.
func schemaFields(s *oaSchema) []apiDocField {
	if s == nil || s.Properties == nil {
		return nil
	}
	fields := make([]apiDocField, 0, len(s.Properties.keys))
	for _, k := range s.Properties.keys {
		fields = append(fields, apiDocField{Name: k, Type: typeLabel(s.Properties.vals[k])})
	}
	return fields
}

// apiDocsPage renders the server-side API documentation page.
func apiDocsPage(resources []mountable, version string) http.HandlerFunc {
	data := buildAPIDocs(resources, version)
	return func(w http.ResponseWriter, r *http.Request) {
		render(w, r, "apidocs.html", data)
	}
}

func pagingParameters() []oaParameter {
	one, limit, size := 1, maxPageSize, defaultPageSize
	return []oaParameter{
		{Name: "page", In: "query", Schema: &oaSchema{Type: "integer", Minimum: &one, Default: &one}, Description: "One-based page number"},
		{Name: "per_page", In: "query", Schema: &oaSchema{Type: "integer", Minimum: &one, Maximum: &limit, Default: &size}, Description: "Records per page; follow the Link response header to retrieve subsequent pages"},
	}
}
func inventoryParameters() []oaParameter {
	out := pagingParameters()
	for _, entry := range [][2]string{{"q", "Unicode case-insensitive text query"}, {"tag", "Exact tag name"}, {"field", "Visible standard or custom field label to filter"}, {"value", "Case-insensitive substring in the selected field"}, {"sort", "Visible standard or custom field label to sort numerically where possible"}, {"dir", "Sort direction: asc (default) or desc"}} {
		out = append(out, oaParameter{Name: entry[0], In: "query", Schema: &oaSchema{Type: "string"}, Description: entry[1]})
	}
	return out
}
func paginatedArrayResp(desc, ref string) oaResponse {
	response := jsonArrayResp(desc, ref)
	response.Headers = map[string]oaHeader{
		"X-Total-Count": {Description: "Total matching records before pagination", Schema: &oaSchema{Type: "integer"}},
		"X-Page":        {Description: "Current one-based page", Schema: &oaSchema{Type: "integer"}},
		"X-Per-Page":    {Description: "Maximum records on this page", Schema: &oaSchema{Type: "integer"}},
		"Link":          {Description: "Relative first, prev and next links preserving all filters", Schema: &oaSchema{Type: "string"}},
	}
	return response
}
