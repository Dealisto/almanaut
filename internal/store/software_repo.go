package store

import (
	"database/sql"
	"fmt"

	"github.com/Dealisto/almanaut/internal/domain"
)

// SoftwareRepo persists software releases in SQLite.
type SoftwareRepo struct{ db DBTX }

// NewSoftwareRepo returns a repository for db.
func NewSoftwareRepo(db *sql.DB) *SoftwareRepo { return &SoftwareRepo{db: db} }

// WithTx binds a repository to tx.
func (r *SoftwareRepo) WithTx(tx *sql.Tx) *SoftwareRepo { return &SoftwareRepo{db: tx} }

// CreateTx inserts a release in tx.
func (r *SoftwareRepo) CreateTx(tx *sql.Tx, s domain.Software) (int64, error) {
	return r.WithTx(tx).Create(s)
}

// GetTx reads a release in tx.
func (r *SoftwareRepo) GetTx(tx *sql.Tx, id int64) (domain.Software, error) {
	return r.WithTx(tx).Get(id)
}

// UpdateTx replaces a release in tx.
func (r *SoftwareRepo) UpdateTx(tx *sql.Tx, s domain.Software) error {
	return r.WithTx(tx).Update(s)
}

// DeleteTx removes a release in tx.
func (r *SoftwareRepo) DeleteTx(tx *sql.Tx, id int64) error {
	return r.WithTx(tx).Delete(id)
}

// Count returns the number of releases.
func (r *SoftwareRepo) Count() (int, error) {
	var n int
	if err := r.db.QueryRow(`SELECT COUNT(*) FROM software`).Scan(&n); err != nil {
		return 0, fmt.Errorf("count software: %w", err)
	}
	return n, nil
}

// Create inserts a release and returns its ID.
func (r *SoftwareRepo) Create(s domain.Software) (int64, error) {
	res, err := r.db.Exec(`INSERT INTO software (name, version, subtype, notes) VALUES (?, ?, ?, ?)`,
		s.Name, s.Version, s.Subtype, s.Notes)
	if err != nil {
		return 0, fmt.Errorf("insert software: %w", err)
	}
	return res.LastInsertId()
}

// Get finds a release by ID.
func (r *SoftwareRepo) Get(id int64) (domain.Software, error) {
	return scanSoftware(r.db.QueryRow(`SELECT id, name, version, subtype, notes FROM software WHERE id = ?`, id))
}

// List returns all releases in catalog order.
func (r *SoftwareRepo) List() ([]domain.Software, error) {
	rows, err := r.db.Query(`SELECT id, name, version, subtype, notes FROM software ORDER BY name, id`)
	if err != nil {
		return nil, fmt.Errorf("query software: %w", err)
	}
	defer rows.Close()
	items := []domain.Software{}
	for rows.Next() {
		s, err := scanSoftware(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list software: %w", err)
	}
	return items, nil
}

// Update replaces a release without changing its relationships.
func (r *SoftwareRepo) Update(s domain.Software) error {
	res, err := r.db.Exec(`UPDATE software SET name=?, version=?, subtype=?, notes=? WHERE id=?`,
		s.Name, s.Version, s.Subtype, s.Notes, s.ID)
	if err != nil {
		return fmt.Errorf("update software: %w", err)
	}
	return rowsAffectedOrNotFound(res)
}

// Delete removes a release by ID.
func (r *SoftwareRepo) Delete(id int64) error {
	if _, err := r.db.Exec(`DELETE FROM software WHERE id = ?`, id); err != nil {
		return fmt.Errorf("delete software: %w", err)
	}
	return nil
}

func scanSoftware(row scanner) (domain.Software, error) {
	var s domain.Software
	if err := row.Scan(&s.ID, &s.Name, &s.Version, &s.Subtype, &s.Notes); err != nil {
		return domain.Software{}, notFound(fmt.Errorf("scan software: %w", err))
	}
	return s, nil
}

// SoftwareUsage counts distinct installations and consumers for a release.
type SoftwareUsage struct {
	Hosts, Services int64
}

// Usage reads one page of counts, including releases with no links.
// Keep the directions in sync with the software form's managed relationships.
func (r *SoftwareRepo) Usage(ids []int64) (map[int64]SoftwareUsage, error) {
	usage := make(map[int64]SoftwareUsage, len(ids))
	err := eachIDBatch(ids, func(placeholders string, args []any) error {
		rows, err := r.db.Query(`WITH page AS (SELECT id FROM software WHERE id IN (`+placeholders+`)),
    links AS (
      SELECT from_id AS release, to_id AS host, NULL AS service FROM relationships
      WHERE from_type='software' AND kind='runs on' AND to_type='host' AND from_id IN page
      UNION ALL
      SELECT to_id, NULL, from_id FROM relationships
      WHERE to_type='software' AND kind='depends on' AND from_type='service' AND to_id IN page
    )
    SELECT release, count(DISTINCT host), count(DISTINCT service) FROM links GROUP BY release`, args...)
		if err != nil {
			return fmt.Errorf("query software usage: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			var counts SoftwareUsage
			if err := rows.Scan(&id, &counts.Hosts, &counts.Services); err != nil {
				return fmt.Errorf("scan software usage: %w", err)
			}
			usage[id] = counts
		}
		return rows.Err()
	})
	return usage, err
}
