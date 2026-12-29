package store

import (
	"database/sql"
	"errors"
	"reflect"
	"testing"

	"github.com/Dealisto/almanaut/internal/domain"
	"go.yaml.in/yaml/v3"
)

func TestSoftwareRepo(t *testing.T) {
	repo := NewSoftwareRepo(newTestDB(t))
	if items, err := repo.List(); err != nil || items == nil || len(items) != 0 {
		t.Fatalf("empty list = %#v, %v", items, err)
	}
	s := domain.Software{Name: "Postgres", Version: "18.0", Subtype: "Database", Notes: "Stable"}
	id, err := repo.Create(s)
	if err != nil {
		t.Fatal(err)
	}
	s.ID = id
	s.Version = "18.1"
	if err := repo.Update(s); err != nil {
		t.Fatal(err)
	}
	if got, err := repo.Get(id); err != nil || got != s {
		t.Fatalf("get = %+v, %v", got, err)
	}
	if err := repo.Delete(id); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Get(id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing get: %v", err)
	}
	if err := repo.Update(s); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing update: %v", err)
	}
}

func TestSoftwareYAMLReplacement(t *testing.T) {
	db := newTestDB(t)
	old := Snapshot{Version: 5, HostTypes: domain.DefaultHostTypes(), Hosts: []domain.Host{{ID: 1, Name: "Node", Type: "vm"}}}
	if err := Import(db, old); err != nil {
		t.Fatal(err)
	}
	repo := NewSoftwareRepo(db)
	id, err := repo.Create(domain.Software{Name: "Postgres", Version: "18.0", Subtype: "SQL engine"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewRelationshipRepo(db).Create(domain.Relationship{FromType: "software", FromID: id, Kind: "runs on", ToType: "host", ToID: 1}); err != nil {
		t.Fatal(err)
	}
	snap, err := Export(db)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Version != 6 || len(snap.Software) != 1 || len(snap.Relationships) != 1 {
		t.Fatal("incomplete export")
	}
	data, err := yaml.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Snapshot
	if err := yaml.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	dest := newTestDB(t)
	if err := Import(dest, decoded); err != nil {
		t.Fatal(err)
	}
	decoded.Software[0].Name = " "
	if err := Import(dest, decoded); err == nil {
		t.Fatal("invalid replacement accepted")
	}
	got, err := Export(dest)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Software, snap.Software) || !reflect.DeepEqual(got.Relationships, snap.Relationships) {
		t.Fatalf("records or links changed: %+v %+v", got.Software, got.Relationships)
	}
	if err := Import(dest, old); err != nil {
		t.Fatal(err)
	}
	if n, err := NewSoftwareRepo(dest).Count(); err != nil || n != 0 {
		t.Fatalf("legacy replacement: %d, %v", n, err)
	}
}

type usageQueryCounter struct {
	DBTX
	queries int
}

func (db *usageQueryCounter) Query(q string, args ...any) (*sql.Rows, error) {
	db.queries++
	return db.DBTX.Query(q, args...)
}

func TestSoftwareUsagePage(t *testing.T) {
	db := newTestDB(t)
	if _, err := db.Exec(`WITH RECURSIVE nums(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM nums WHERE n<101)
 INSERT INTO software(name) SELECT printf('Engine-%03d',n) FROM nums;
 INSERT INTO relationships(from_type,from_id,kind,to_type,to_id)
 SELECT 'software',id,'runs on','host',1 FROM software;
 INSERT INTO relationships(from_type,from_id,kind,to_type,to_id) VALUES
 ('software',2,'runs on','host',1),('service',1,'depends on','software',2),
 ('service',1,'depends on','software',2),('software',2,'runs on','service',2);`); err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for i := int64(2); i <= 101; i++ {
		ids = append(ids, i)
	}
	counter := &usageQueryCounter{DBTX: db}
	usage, err := (&SoftwareRepo{db: counter}).Usage(ids)
	if err != nil || counter.queries != 1 || len(usage) != len(ids) {
		t.Fatalf("page: %d queries, %d entries, %v", counter.queries, len(usage), err)
	}
	for _, id := range ids {
		want := SoftwareUsage{Hosts: 1}
		if id == 2 {
			want.Services = 1
		}
		if usage[id] != want {
			t.Fatalf("software %d: %+v, want %+v", id, usage[id], want)
		}
	}
}
