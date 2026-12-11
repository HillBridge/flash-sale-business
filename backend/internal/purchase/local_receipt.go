package purchase

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// LocalReceipt describes only the simulator. Missing records include legacy
// paid orders and must not be interpreted as evidence of real payment.
type LocalReceipt struct {
	State       string     `json:"state"`
	OrderStatus string     `json:"order_status"`
	ID          string     `json:"id,omitempty"`
	AmountFen   *int64     `json:"amount_fen,omitempty"`
	Currency    string     `json:"currency,omitempty"`
	CreatedAt   *time.Time `json:"created_at,omitempty"`
}

func (s Service) GetLocalReceipt(ctx context.Context, userID, orderID string) (LocalReceipt, error) {
	var receipt LocalReceipt
	var id, currency sql.NullString
	var amount sql.NullInt64
	var created sql.NullTime
	err := s.DB.QueryRowContext(ctx, `SELECT o.status,r.id,r.amount_fen,r.currency,r.created_at FROM flash_sale.orders o LEFT JOIN flash_sale.local_payment_receipts r ON r.order_id=o.id WHERE o.id=$1 AND o.user_id=$2`, orderID, userID).Scan(&receipt.OrderStatus, &id, &amount, &currency, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return LocalReceipt{}, ErrOrderNotFound
	}
	if err != nil {
		return LocalReceipt{}, err
	}
	receipt.State = "not_recorded"
	if id.Valid {
		receipt.State = "recorded"
		receipt.ID = id.String
		value := amount.Int64
		receipt.AmountFen = &value
		receipt.Currency = currency.String
		valueTime := created.Time
		receipt.CreatedAt = &valueTime
	}
	return receipt, nil
}
