package purchase

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

var ErrPaymentUnavailable = errors.New("order cannot be paid")

// PayLocal simulates a payment entirely inside PostgreSQL; it never moves money.
func (s Service) PayLocal(ctx context.Context, userID, orderID string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var eventID, status, currency string
	var amount int64
	err = tx.QueryRowContext(ctx, `SELECT event_id FROM flash_sale.orders WHERE id = $1 AND user_id = $2`, orderID, userID).Scan(&eventID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrOrderNotFound
	}
	if err != nil {
		return err
	}
	// Every stock-changing flow locks inventory before the order row.
	var lockedEvent string
	if err := tx.QueryRowContext(ctx, `SELECT event_id FROM flash_sale.inventories WHERE event_id = $1 FOR UPDATE`, eventID).Scan(&lockedEvent); err != nil {
		return fmt.Errorf("lock inventory: %w", err)
	}
	err = tx.QueryRowContext(ctx, `SELECT status, amount_fen, currency FROM flash_sale.orders WHERE id = $1 AND user_id = $2 FOR UPDATE`, orderID, userID).Scan(&status, &amount, &currency)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrOrderNotFound
	}
	if err != nil {
		return err
	}
	if status == "paid" {
		return tx.Commit()
	}
	if status != "pending_payment" {
		return ErrPaymentUnavailable
	}
	res, err := tx.ExecContext(ctx, `UPDATE flash_sale.orders SET status = 'paid' WHERE id = $1 AND status = 'pending_payment' AND expires_at > clock_timestamp()`, orderID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrPaymentUnavailable
	}
	res, err = tx.ExecContext(ctx, `UPDATE flash_sale.inventories SET reserved_quantity = reserved_quantity - 1, confirmed_quantity = confirmed_quantity + 1 WHERE event_id = $1 AND reserved_quantity > 0`, eventID)
	if err != nil {
		return err
	}
	n, err = res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("reserved inventory missing")
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO flash_sale.inventory_movements (order_id, action) VALUES ($1, 'confirm')`, orderID); err != nil {
		return fmt.Errorf("record inventory confirmation: %w", err)
	}
	id, err := newID()
	if err != nil {
		return fmt.Errorf("generate local receipt id: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO flash_sale.local_payment_receipts (id,order_id,amount_fen,currency) VALUES ($1,$2,$3,$4)`, id, orderID, amount, currency); err != nil {
		return fmt.Errorf("record local payment: %w", err)
	}
	return tx.Commit()
}
