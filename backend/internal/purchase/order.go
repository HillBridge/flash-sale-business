package purchase

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var ErrOrderNotFound = errors.New("order not found")

type Order struct {
	ID        string    `json:"id"`
	EventID   string    `json:"event_id"`
	Status    string    `json:"status"`
	AmountFen int64     `json:"amount_fen"`
	Currency  string    `json:"currency"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (s Service) GetOrder(ctx context.Context, userID, id string) (Order, error) {
	var order Order
	err := s.DB.QueryRowContext(ctx, `SELECT id, event_id, status, amount_fen, currency, created_at, expires_at FROM flash_sale.orders WHERE id = $1 AND user_id = $2`, id, userID).Scan(&order.ID, &order.EventID, &order.Status, &order.AmountFen, &order.Currency, &order.CreatedAt, &order.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Order{}, ErrOrderNotFound
	}
	return order, err
}
