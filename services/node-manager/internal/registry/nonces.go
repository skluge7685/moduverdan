package registry

import (
	"context"
	"errors"
	"fmt"
)

// consumedNonceRetention keeps consumed nonces well beyond the 30-second
// delegation lifetime in the contract, so a nonce is never deleted while a
// delegation carrying it could still be accepted. The margin covers clock
// differences between the gateway, this service and the database.
const consumedNonceRetention = "1 hour"

// PruneConsumedDelegations deletes at most limit consumed nonces older than the
// retention window and returns how many rows were removed. Callers repeat it
// until it returns less than limit, so each call stays bounded.
func (s *Store) PruneConsumedDelegations(ctx context.Context, limit int) (int64, error) {
	if limit < 1 || limit > 10000 {
		return 0, errors.New("prune limit must be between 1 and 10000")
	}
	tag, err := s.pool.Exec(ctx, `
		DELETE FROM node_manager.consumed_delegations
		WHERE nonce IN (
			SELECT nonce FROM node_manager.consumed_delegations
			WHERE consumed_at < now() - $1::interval
			ORDER BY consumed_at
			LIMIT $2
		)`, consumedNonceRetention, limit)
	if err != nil {
		return 0, fmt.Errorf("prune consumed delegations: %w", err)
	}
	return tag.RowsAffected(), nil
}
