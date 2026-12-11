package purchase

import (
	"context"
	"fmt"
)

// ExpireBatch is for the local test flow, where no external payments exist.
// Before integrating a payment provider, replace this with a payment-aware flow.
func (s Service) ExpireBatch(ctx context.Context, limit int) (int, error) {
	if limit < 1 || limit > 1000 {
		return 0, fmt.Errorf("invalid batch size")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT id, event_id FROM flash_sale.orders WHERE status = 'pending_payment' AND expires_at <= statement_timestamp() ORDER BY event_id, id LIMIT $1`, limit)
	if err != nil {
		return 0, err
	}
	type expiredOrder struct{ id, eventID string }
	var orders []expiredOrder
	for rows.Next() {
		var order expiredOrder
		if err := rows.Scan(&order.id, &order.eventID); err != nil {
			rows.Close()
			return 0, err
		}
		orders = append(orders, order)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	count := 0
	for _, order := range orders {
		var lockedEvent string
		if err := tx.QueryRowContext(ctx, `SELECT event_id FROM flash_sale.inventories WHERE event_id = $1 FOR UPDATE`, order.eventID).Scan(&lockedEvent); err != nil {
			return 0, fmt.Errorf("lock inventory: %w", err)
		}
		changed, err := tx.ExecContext(ctx, `UPDATE flash_sale.orders SET status = 'cancelled' WHERE id = $1 AND status = 'pending_payment' AND expires_at <= statement_timestamp()`, order.id)
		if err != nil {
			return 0, err
		}
		n, err := changed.RowsAffected()
		if err != nil {
			return 0, err
		}
		if n == 0 {
			continue
		}
		res, err := tx.ExecContext(ctx, `UPDATE flash_sale.inventories SET available_quantity = available_quantity + 1, reserved_quantity = reserved_quantity - 1 WHERE event_id = $1 AND reserved_quantity > 0`, order.eventID)
		if err != nil {
			return 0, err
		}
		n, err = res.RowsAffected()
		if err != nil {
			return 0, err
		}
		if n != 1 {
			return 0, fmt.Errorf("reserved inventory missing for event %s", order.eventID)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO flash_sale.inventory_movements (order_id, action) VALUES ($1, 'release')`, order.id); err != nil {
			return 0, fmt.Errorf("record inventory release: %w", err)
		}
		count++
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return count, nil
}
