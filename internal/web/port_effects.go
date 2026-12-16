package web

import (
	"database/sql"

	"github.com/Dealisto/almanaut/internal/domain"
	"github.com/Dealisto/almanaut/internal/store"
)

func portConnectionEffects(ports *store.PortRepo, rs resource[domain.Port]) func(*sql.Tx, *domain.Port, *domain.Port) (mutationEffects, error) {
	return func(tx *sql.Tx, old, next *domain.Port) (mutationEffects, error) {
		var id, peerID int64
		if old != nil {
			id = old.ID
		}
		if next != nil {
			peerID = next.PeerPortID
		}
		before, err := ports.WithTx(tx).ConnectionPeers(id, peerID)
		if err != nil {
			return nil, err
		}
		return recordRelatedUpdates(tx, rs, before), nil
	}
}

func nicPortEffects(ports *store.PortRepo, rs resource[domain.Port]) func(*sql.Tx, *domain.NIC, *domain.NIC) (mutationEffects, error) {
	return func(tx *sql.Tx, old, next *domain.NIC) (mutationEffects, error) {
		if old == nil {
			return nil, nil
		}
		before, err := ports.WithTx(tx).ForNIC(old.ID)
		if err != nil {
			return nil, err
		}
		return recordRelatedUpdates(tx, rs, before), nil
	}
}
